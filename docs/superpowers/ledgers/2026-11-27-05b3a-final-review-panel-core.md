# Final review — plan 5b-3 part A — slice: panel core

Range 8caee75..c66b1b9. Slice: `internal/panel/orchestrator`, `monitor`,
`store` (with migrations), `agentapi`, `panel.go`, `servers.go`,
`listener_impl.go`. Read-only review; no test was run.

## What I read

Read fully (every changed line, and the whole function around it from the
tree where the hunk was not enough):

- `agentapi/pair.go` (diff); `monitor/{alerts,monitor,promote,state,status}.go`
  (diff); `store/*` (diff, plus `migrate.go` and the tail of `tokens.go`);
  `panel.go`, `servers.go` (diff).
- `orchestrator/promote.go` lines 236–1864 from the tree, and the diff of
  its head (StartPromote); `promote_lockrecord.go`, `promote_refuse.go`,
  `promote_sent.go`, `promote_unlock.go`, `quarantine_retry.go`,
  `flags.go` whole; `agentjob.go` 14–240; `approval.go` whole;
  `runner.go`: every hunk, and from the tree `createJob`, `refuseBusy`,
  `launch`/`loop`/`execute`, `confirmDrop`, `Approve`, `Retry`,
  `supersededBy`, `Cancel`, `Resume`/`resumeJobs`, `cancelJob`, `jobState`,
  `run`, `fail`, `setJob`, `save`/`saveState`, `callWithin`;
  `promote_view.go` hunks and the body of `PromoteView`; `gate.go`,
  `gate_port.go`, `prepare_master.go`, `resync.go`, `create_replica.go`,
  `change_databases.go` hunks.

Sampled only: `oldmaster.go` (`oldMasterOf`, `StartLeftover`,
`StartSalvage`), `tls.go` and `prepare_master.go` (the start checks),
`controls.go` (direct calls), `monitor/settings.go` (bounds), the rest of
`gate.go`, `create_replica.go` and the Monitor outside the hunks.
`listener_impl.go` has no change in the range and was not read. Across the
seam I read `web/handlers_jobs.go:552-657` (how Ulangi reaches `Retry`) and,
in the agent, `drivers/mysql/status.go:17-38`, `promote_pending.go`, and the
entry of the lock/unlock handlers (`promote_lock.go:104-160, 570-590`). Of
the tests I read `promote_sent_fail_test.go:160-193` and searched test names
for the paths of the two Important findings (none covers them).

## Strengths

- **"Sent" is stored before the command goes out, or nothing is sent**
  (`agentjob.go:95-105`, `promote.go:551-568` for the lock). The state on
  disk can only err towards "may have happened". The same shape is used for
  the lock record: an error never wipes it, only a refusal with a code the
  agent gives before it locks puts the old times back (`lockRefused`,
  `promote.go:608-618`).
- **No "nothing happened" without evidence.** `promoteSentVerdict`
  (`promote_sent.go:157-200`) never concludes "over" from a read-only status
  alone; `read_only` ON with `super_read_only` OFF is never "over"; the
  agent's `PromoteRequest` beats the held job id and the bound B; a failed
  `job.status` reads "may still run". The agent side reads the pending flag
  before MySQL's flags (`status.go:19-22`), which is the order that makes
  the panel's reading sound.
- **Verdict before `startMu`, applied under it against the same job**
  (`settleSentRetry`, `promote_sent.go:349-352`): a job whose params, status
  or step changed in between answers P6 instead of acting on a stale read.
  `FailSentPromote` and `MarkPromoteNotSent` change the job and its
  promotion in one transaction, conditional on the params read
  (`store/jobs.go:432-490`); the lock is lifted only after that commit.
- **The unlock is never sent for a sent job, a running job or a superseded
  one, and the checks run three times** (first, before the send with the
  master marked in flight, and again before the record is stored;
  `promote_unlock.go:383-472`). While the mark stands, a Retry, a promote
  start and a second unlock answer P11. The defer order in `Retry`
  (`runner.go:1085-1092`) releases `startMu` before the lock of a promotion
  proven over is lifted, and the mark is removed on every path.
- **One meaning of the two flags.** Every panel decision goes through
  `monitor.NoWrites` / `noWrites` / `appsWrite`
  (`grep SuperReadOnly internal/panel` shows eleven uses, none reads one
  flag alone to mean "locked"). Agent 0.2.0 already sends both flags in
  the health snapshot and in `mysql.status` (checked at 8caee75), so no
  old-agent snapshot reads as "lock lost".
- **The lock record covers every planned promotion of the master, not the
  latest**, stops at a finished promotion, and inside its `Until` no report
  can prove it gone (`promote_lockrecord.go:81-121`). Loads and their
  Ulangi and Setujui are refused while it stands; the emergency keeps the
  clock rule only, as the spec demands.
- **Live means live**: `monitor.Live` (`monitor.go:91-97`) rejects backlog,
  restored, offline, zero-time and negative-age reports; `Restored` is kept
  in memory only, as the spec asked.
- **Agent text**: every new place I found labels and bounds it
  (`unlockRefusal` → `AgentQuote`, `promoteUndo` → `logf`, pairing fields →
  `boundText`), and every new branch is picked from typed fields or codes;
  the one sentence read is the sanctioned "tidak dikunci untuk promosi",
  and only from an answer the agent sent (`promote_unlock.go:268`).
- **Migrations** 0014 and 0015 are additive `ADD COLUMN`s with defaults,
  applied each in its own transaction; a 0.2.0 binary refuses the newer
  schema with a clear error (`store/migrate.go:48-50`).
- **The pending-quarantine round** (`quarantine_retry.go`): per-server lock
  with a stated lock order, a bound taken after the lock, a refusal that
  only slows the round, and the decision made again under the lock.

## Issues

### Critical (must fix)

None found. I found no path in this slice on which the panel opens a master
beside another writable server: every panel unlock goes through the master's
agent with the candidate's credential, and none is sent for a job stored as
sent.

### Important (should fix)

**I-1. A Cancel that races the send leaves a canceled promote job that is
stored "sent": no Ulangi, no unlock button, and every later promote of the
topology refused.**
`runner.go:1327-1343` (`Cancel`), `runner.go:1587-1660` (`cancelJob`),
`agentjob.go:95-105`, `promote.go:1062-1065`.

`Cancel` reads the job from the store, sees `PromoteSent` false, and only
then cancels the job's context. Nothing ties that read to the job's
goroutine, which between the end of "Replika mengejar" and the send runs
only store writes (`setStep`, `setJob`, `setStep`, `GetPromotion`) and then
`markPromoteSending`, which stores `PromoteSent` without looking at the
context. When the topology has no MySQL certificate there is no agent call
in that stretch at all (`peerCred` returns before `trustCAOn`), so the
window is several SQLite writes wide, not one instruction.

Failure path: the operator presses Batalkan while a planned promote sits in
"Replika mengejar"; the catch-up ends at that moment. `Cancel` passes its
check; the goroutine stores "sent" and calls `mysql.promote` with a context
that is canceled now or a moment later (the command may or may not have
left); `run` returns on `ctx.Err()` without `fail`; `cancelJob` reads the
job again, `promoteUndo` returns at once because `PromoteSent` is set (so
the promotion row keeps status `running`), and the job is stored
`canceled`.

From then on:
- "Ulangi" answers `ErrJobFinished` (`runner.go:1177-1178`);
  `sentRetryVerdict` only reads failed or partial jobs, so the candidate's
  evidence is never read.
- "Buka kunci promote" answers P1, "Tekan Ulangi pada pekerjaan ini"
  (`promote_unlock.go:300-301`): an exit that does not exist. T15b and T12c
  name that same button for the standing lock record.
- Every promote of the topology, planned or emergency, is refused for ever
  with "promote sebelumnya di topologi ini belum tuntas; buka pekerjaannya
  dan tekan Ulangi" (`promote_refuse.go:228-230`): the promotion row is
  `running` and nothing can change it (a panel restart only settles jobs
  that are running).
- If the command did leave, the candidate may open writes while the panel
  shows a canceled job and never swaps the topology: a half-done promotion
  that cannot be finished from the panel.

The race predates the branch (8caee75 stored `PromoteSent` in the step too),
but spec 5.2 row 3 now states "pembatalan hanya mungkin sebelum dikirim",
and the texts this branch adds send the operator to buttons that are not
there in this state. No test covers it.

Fix: in `cancelJob`, a promote whose stored state is `PromoteSent` or
`PastPoint` is not canceled; it ends as `promoteFailed` ends it (the
verdict, then partial or "not sent" and failed), so row 5 applies. Then the
check in `Cancel` is only a courtesy.

**I-2. Any newer job on the old master makes a partial promote job
"superseded": its Ulangi is refused, and the promotion stays partial and
blocks every later promote. Not introduced by this branch (same code at
8caee75); the branch adds partial states that reach it.**
`runner.go:1113` and `1221-1242` (`supersededBy`: `NewerJobExists` is asked
for every kind before `promoteSupersededBy`), `promote_refuse.go:228-230`.

A promote job's `ServerID` is the old master. `refuseBusy` only refuses
while a job is active, and a partial promote job is not. So these start
while a promotion is partial, each as a newer job of that server:
"Periksa data tertinggal" and "Amankan data tertinggal"
(`oldmaster.go:226-271`), "Bangun ulang sebagai replika"
(`create_replica.go:233`, target = old master), and before the swap
"Siapkan master", "Pasang sertifikat MySQL" and the TLS tightening on the
master (`prepare_master.go:37-69`, `tls.go:58-85`, `496-538`).

Failure paths:
- Past the point of no return: an emergency promote ends partial because
  the old master's agent refused the quarantine, or a replica refused its
  repoint. The operator runs "Periksa data tertinggal" on the old master,
  the natural next step. Ulangi of the promote now answers "pekerjaan ini
  sudah tidak berlaku: server ini sudah punya pekerjaan yang lebih baru;
  mulai pekerjaan baru bila perlu", the page hides the button, and the
  promotion can never become `done`. Months later the new master dies: the
  emergency promote is refused with "buka pekerjaannya dan tekan Ulangi".
- Sent, outcome unknown (row 5, new in this plan): while the candidate is
  away someone installs the MySQL certificate on the master (the TLS gate
  row names that as its fix). When the candidate returns, the one exit the
  spec leaves (section 8: "kandidat kembali dan Ulangi menilainya") is
  refused as superseded, also when the candidate has opened writes.

This is the binding anti-goal's "gerbang yang menahan promote setengah
jalan", and the constraint that Ulangi after the point of no return is
never held back. The rebuild path already has the exception for its own
case (`NewerJobExistsExcept` for an unsettled rebuild); the promote path
has none. No test covers a promote job with a newer job on its server.

Fix: for a promote job, skip the generic newer-job check (
`promoteSupersededBy` already judges a newer promotion and a changed
topology), or count only newer promote jobs.

### Minor

**M-1. A load refused while the planned promote that holds the lock is
still running gets T15b, which names a button that job does not have.**
`resync.go:78` before `:81`, `create_replica.go:159` before `:162`,
`runner.go:1105` (Ulangi of a load) and `:1015` (Setujui);
`promote_lockrecord.go:125-152` (a record has no job-status filter).
Before the branch a Resync during a running promote answered "promote
sedang berjalan di topologinya"; now the lock check comes first and says
"… oleh promote terencana sebelumnya … Tekan "Buka kunci promote" pada
pekerjaan promote <id> dulu", for a job that is running and offers no such
button (a POST answers "promote masih berjalan"). The refusal itself is
right (and for the load's Ulangi it is new protection); only the text is
false for a few minutes. Fix: ask `refuseBusy` first, or let the load
refusal skip records of active jobs' text.

**M-2. For an agent without the `promote_request` field, the evidence is
read in the wrong order.** `promote_sent.go:160-199`: the flags are read
first, `job.status` second. An agent job that opens writes and ends between
the two reads is taken as "over" ("ended" with both flags ON read earlier),
also when its state is `succeeded`. The panel then stores "not sent", says
T13/T13b ("masih baca-saja", false) and, for a planned promote, asks the
master to unlock; the master's agent refuses because the candidate is
writable, so no second writable master results, but the job is failed while
the candidate is the master in fact. Reachable only for a job sent to a
0.2.0 agent before the panel was updated and retried while that agent job
is in its last statements. Fix: read `job.status` before `mysql.status`
(the order the agent uses for its own flag), or never take `succeeded` as
"over".

**M-3. "Proven gone by a live report" does not ask that the report was
taken after the record's `Until`.** `promote_lockrecord.go:105-110`,
`156-159`. The spec says a report *after* the deadline; the code asks only
that the report is live now. With the default settings a live report is at
most 6 minutes old and so cannot predate a lock whose `Until` is 31 minutes
or more after the request. But `StaleAfter` is 3 × `SummaryEvery`
(`monitor/settings.go:102`), which Pengaturan accepts up to 3600 s (a page
that needs no password): then a report from before the lock is "live" for 3
hours, and it would prove a standing lock gone if no newer report arrived.
Fix: also require `v.ReceivedAt` not before `rec.Until`.

**M-4. `Retry` of a planned job overwrites the `LockUnlocked` it has just
stored.** `runner.go:1130-1135`: `refusePlannedRetryWhileLockStands` may
store `LockUnlocked` on this very job (`storeLockGone`,
`promote_lockrecord.go:203-223`); `confirmPlannedRetry` then writes the
params back from the `j` read before that (`promote.go:1846-1851`). Harmless
when the retry runs (it locks again at once); when `ReopenJob` or `launch`
fails after it, the record "stands" again until the next settle and P9 is
logged twice. Fix: read the job again after the settle.

**M-5. The `master_locked` alert still ends with the root command without
its condition and without the new button.** `monitor/alerts.go:1085-1086`
(unchanged text): "Bila master dikunci untuk promosi dan kandidatnya
hilang, … sudo dbpanel agent unlock-master". In the sent-and-silent state
this is the alert the operator gets (Telegram included), and it lacks what
T14t demands first (the candidate is not and will not become master). The
branch only trims the full stop before it (`alerts.go:200`). The agent's
question C9 softens it. For the owner's text list.

## Triage of the deferred list (this slice)

Items that belong to the agent or the CLI (Task 20a M1, M3, M5, M-A, O1,
O5, O6; Task 19 M1 to M4; Task 20 M1 to M4; Task 21 all; Task 22 M-2, M-3;
the docs items N-5, N-6, M-9) are not triaged here.

- **M-C, stale file:line in `agentPromoteJobBound`'s comment** — can wait.
  After 0a826b6 the comment says the lines are those of agent 0.2.0 at
  8caee75, which do not move; the values are compared by a test.
- **WEIGH FIRST (controller): failed, not past the point, candidate holds
  its own transactions** — can wait; no dead end on the panel side. While
  the lock record stands Ulangi answers T12b; "Buka kunci promote" is
  offered, the master's agent refuses, and the panel's own tail is T11
  (candidate read both ON, or not read), which names `unlock-master`. Once
  the master is open the candidate is not eligible ("Mempunyai transaksi di
  luar master"), so Ulangi of that job and a new promote to it are refused,
  a promote to another replica is not, and Resync of the candidate is
  allowed again. So yes: for the master the exit is the root command, and
  it is named. **Second half** (emergency past the point, old master back
  and quarantined, candidate fallen back to both ON): the panel cannot take
  `PastPoint` back and has no other button; the job's only exit is that the
  agent's rerun of `mysql.promote` succeeds. Whether it does is the agent
  reviewer's question; if it does not, this is a dead end and must be
  fixed, but not in this slice.
- **Texts imprecise for some flag combinations (T24 "(super_read_only
  mati)", T14 for an ON/OFF candidate, T14u, …)** — can wait, owner's text
  list. One note: T14 for a candidate read `read_only` ON /
  `super_read_only` OFF says "belum bisa dibaca … sesudah agent kandidat
  tersambung", which names an exit that changes nothing in that state. A
  working one exists and is not named there: "Kunci lagi" on the
  candidate's page stores both flags ON, after which Ulangi can reach a
  verdict. Worth a P-text.
- **WEIGH FIRST: the agent's unlock refusal cut at 300 characters; is the
  named exit visible in every state?** — can wait. Yes, in the panel's own
  words after the cut: T11 names the command when the candidate reads both
  ON or cannot be read (`promote_unlock.go:174`), T11c names "kunci lagi …
  lalu tekan tombol ini lagi" when it reads anything else, T11d names the
  old-master box. What can be cut is the agent's reason, not the exit.
  Cheap improvement: quote this refusal at `maxLogLine`, or add it to the
  job log (a refused unlock writes no job log line today).
- **The panel does not show the guard's kept reason** — can wait (part B).
- **Task 19, outside the diff, WEIGH FIRST: the agent's promote-lock
  refusal names `unlock-master`** — from this slice: can wait; the text is
  shown labelled as the agent's, and the command now asks (C9). The agent
  reviewer decides on the wording.
- **Task 22 M-1, the step error names a code the end request has just
  removed** — can wait. `fail` builds the step text first and ends the
  approval after it (`runner.go:2033-2063`), so the page shows a dead code
  next to T21. Reached only when the approval lapses in the middle of a
  job; the next Ulangi shows a new code. Small fix when convenient: word
  that step error without a code.
- **Task 22 M-4, nothing ends the approval on a panel restart mid-job** —
  can wait; the 24-hour limit is a named residual (spec 8, R-203).
- **Task 22 M-5, the bound of the end request proven by reading** — can
  wait; read again here (`approval.go:853-862`: `cancelTimeout`, on a
  context that is not the job's).
- **Task 22, not verified: could a cancel racing the step send the end
  request twice?** — checked by reading: no. `fail` runs only when the
  context was not canceled; a Cancel that arrives during `fail` is queued,
  and `cancelJob` returns at once for a job already failed
  (`runner.go:1588-1591`). A second request would be harmless anyway.
- **Task 22 re-review, WEIGH FIRST: after a second promotion no topology
  names the first old master; T21/P14 name an exit that is not offered** —
  can wait. The lines are written when the rebuild fails and are true then.
  After a later emergency promotion that server's rebuild job is superseded
  ("master topologi ini sudah berganti") and a new rebuild is refused
  ("bukan master lama topologi ini"); what remains is deleting the server
  and the README guide. That gap is older than this plan and wants a design
  (part B), not a text change.
- **Task 22 re-review: the agent ended the quarantine, the panel lost the
  answer, T21/P14 logged all the same** — can wait; Ulangi of the connect
  step stores the settle.
- **No test cancels a rebuild while it waits for approval** — can wait
  (test gap; `execute` hands a cancel to `cancelJob` whatever the status).
- **Task 24, WEIGH FIRST: the agent's refusal for an ON/OFF candidate ends
  "atau ulangi promote ke kandidat itu"** — from this slice: can wait; the
  panel's T11c tail after it names a step that works. Agent text.
- **Task 24, B1 says "gagal sebelum master diganti"; the code checks only
  before `mysql.promote` is sent** — can wait, owner's text list. The code
  is the right one (F13).
- **Owner's list, WEIGH FIRST: after the root exit, Ulangi on that job
  once the candidate's host boots writable carries the promote on** — can
  wait, but it must reach the owner as a risk of part A. `settleSentRetry`
  does what spec 5.2 row 5 says (writable → past the point, no password, no
  gate), and the binding constraint forbids a gate there, so a guard is a
  design item. What the code already knows and does not use: the panel
  itself stored that this job's lock is gone because the master reported
  writable (P9). A warning on the job page from that fact would be a text,
  not a gate. The data is stranded on the quarantined old master, not
  deleted (its rebuild still needs root's approval and the salvage tools
  still read it).
- **Gate observation `TestE2ERelockAlert`** — the controller's.

None of the deferred items of this slice needs a fix before merge.

## Declined to judge

- A sent promote whose candidate never returns (or was removed from the
  panel) stays partial and blocks other promotes: named residual, spec 8.
- A hostile logged-in session pressing "Buka kunci promote", Batalkan, or
  Ulangi of a sent or past-point promote without the password: by design
  (spec 5.2, F13, section 8).
- An emergency promote not held back by offline or unread replicas: spec 8.
- A compromised master agent reporting both flags off to clear a lock
  record: spec 8.
- The gate rows' use of live reports, and the backup tick avoided with an
  old report: part B.
- `lockCandidates` failing closed when an old promote job's params cannot
  be read, which also refuses an emergency promote: same behaviour at
  8caee75, a corrupt-store case.
- `SwapMaster` run again by an Ulangi from the quarantine step sets
  `cutover_pending` again and rewrites the source address: outside the
  diff's logic, older than this plan.
- T11b ("agent tidak tersambung") shown for an unlock that timed out with
  the agent connected: ruling K12.
- The web handlers (tokens, the window, CSRF, what needs a password), the
  agent's guards and the README: other reviewers' slices; I looked only at
  the calls named under "What I read".
- Behaviour on MySQL other than 8.0, and anything a test run would show: I
  ran nothing.

## Assessment

**Ready to merge? With fixes.** The safety core of this slice (sent before
send, evidence before "nothing happened", the unlock rules, the both-flags
rule, the lock record) is sound and I found no path to two writable
masters. I-1 should be fixed before merge: it is a small change and the
state it leaves has no exit. I-2 is older than the branch, so not a
regression, but it defeats the plan's own rule that a half-done promote is
never held back; fix it now or record it as a named risk of part A.
