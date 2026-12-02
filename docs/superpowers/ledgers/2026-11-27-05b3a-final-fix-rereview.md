### Finding Verdicts

I read the whole diff file (1728 lines) in three passes. Beyond the diff I read only the code it touches or the code the questions depend on: `promote.go` 224-560 and 768-800, `promote_open.go` 95-300, `promote_files.go` 205-216, `runner.go` 481-640, 1180-1310 and 2029-2110, `agentjob.go` 20-175, `promote.go` (panel) 160-240 and 960-1150, `promote_sent.go` 100-260, `promote_unlock.go` 30-95, `monitor/status.go` 175-205, `promote_view.go` 295-320 and `promote_refuse.go` 225-250. I ran no tests.

**A1: ADDRESSED.**
- Before the fix, the reviewer's case held: a former master, an emergency promote, the receiver running at the start, no marker, the old master unreadable. It is now trusted. `trusted := pre != nil || (running && !earlier && merr == nil)` is at `internal/agent/drivers/mysql/promote.go:557-559`, and `ownWritesHeld` returns "" on it at `:652-656`. `restore` then clears the marker and runs `START REPLICA`.
- The claim that `restore` is reached only while writes stayed closed holds:
  - `openWrites` is reached only from `promote.go:280` with `step == openVerify`, which `resumeOpen` returns only for both flags ON (`:315-325`). `lockedVerdict` changes nothing (`:346-411`).
  - Every `restore` call before `opening = true` (`:614`) comes before `sendWriteOpening`. The two calls inside it (`promote_open.go:154`, `:162`) are excluded by `trusted && !opening`.
- Measured: `Last_IO_Errno` survives `STOP REPLICA IO_THREAD`. The report shows the log line.
- O1 is done. The returned text is `held + ". Penyebab pembatalan tercatat di log pekerjaan ini"` (`:573`), and the cause goes to the job log first. "catatan promote dibiarkan" appears only when `wroteMarker` is set, which happens after `writeOpeningConn` succeeds (`:606`, `:635-640`).
- The returned hold text is asserted in full in three tests (diff lines 849-856, 1074-1081, 1128-1135).

**A2: ADDRESSED.**
- Both refusals now end with `unlockBySelfText(l.Deadline)` (`promote_lock.go:597`, the second call, `:639`, `:680`). That text names the lock's deadline and the condition that the agent was not restarted. Both conditions match the guard: it does nothing before the deadline, and after a restart it keeps the lock with no credential.
- The text says the conditions are necessary, not that they are enough, so it is true in every state that reaches it.
- "atau ulangi promote ke kandidat itu" is gone. The button it names, "Buka kunci promote", is the only one that sends `mysql.unlockPromote`.
- Both texts are asserted in full (diff lines 683-716).

**A3: ADDRESSED.** `pins.go:222-231`:
- A lock set for a candidate points at the promote job, with "Buka kunci promote" for a promote not sent and "Ulangi dari tahap ini" for a sent one. A `lock-master` lock (`Candidate == CLILockCandidate`) keeps `unlock-master`.
- Both texts are asserted in full (`pins_test.go`, diff lines 327-350).
- Both named exits work in their states:
  - When the candidate cannot be read, "Buka kunci promote" either opens the lock or answers T11. T11 ends with `textUnlockNoResync`, which names `unlock-master` with its condition (`promote_unlock.go:46-48`).
  - "Ulangi dari tahap ini" reads the candidate (`promote_sent.go:157`). It can answer T14t, which names the root command in the one state where the spec allows it.

**B1: ADDRESSED.** `cancelJob` (`runner.go:1610`, `:1617-1623`) reads the job's final stored state on the job's own goroutine, after `run` returned (`loop`/`execute`, `runner.go:558-585`). A promote stored as sent or past the point goes to `endSentPromoteOnCancel` (`:1700`). That function calls `promoteFailed`, which uses `WithoutCancel(lj.ctx)` (`promote.go` panel `:991-992`), so the candidate is read even though the job's context was canceled. The agent's `job.cancel` is never called on this path. `Cancel` itself is unchanged except for the test seam (`:1360-1362`).

**B2: ADDRESSED.**
- `supersededBy` (`runner.go:1244-1250`): for a promote job, only `NewerJobOfKindsInTopology(..., KindPromotePlanned, KindPromoteEmergency)` (`store/jobs.go:271`) supersedes it. The rule for every other kind is unchanged (`unsettled` → `NewerJobExistsExcept`; default → `NewerJobExists`).
- Tests cover six kinds on the old master, a newer promote, and a non-promote job.

### Answers to the five questions

**1. Hold under an earlier run's marker (bd31786).**

There are three states in which the hold can be reached. Each needs the old master unreadable at the rollback and the server's own uuid in `gtid_executed` (`promote.go:657-663`).
- (a) Replication was stopped at the start. Through the panel this is reachable only by resending a job: a stopped candidate is not eligible (`promote_view.go:309-312`).
- (b) A marker existed at the start and replication was running. This is the case bd31786 adds.
- (c) The write-opening statement had been sent.

After any of the three, the server looks the same to the panel:
- Flags ON/ON, the marker kept, and the receiver stopped by this run. In (b) the test shows "receiver OFF, applier ON" with `Last_IO_Errno` still set; in (a) and (c) both threads are off.
- `monitor/status.go:189-191` therefore reads it as `StatusStopped`, "Berhenti dengan error".
- The candidate is not eligible (`promote_view.go:309-310`). A new promote is refused, and so is a promote job's Ulangi.
- The panel's `promoteFailed` reads `sentOver` and fails the job. On Ulangi, the panel's T13 then says "Mulai promote darurat baru dari halaman master", and the start checks refuse that.

What the returned text names: `textOldUnread` names only "hubungi administrator MySQL, yang memeriksa hal itu begitu master lama bisa dibaca" (`promote.go:677-682`). That is a person, not a button or a command. In an emergency the old master may never be readable again.

So yes, a reachable state exists in which the server is refused by the panel with no working button and no named command. It is the residual that ruling R53 accepted for (a); bd31786 extends it to (b), and (c) is in it too. None of these states is new compared with fb18c85, where every unreadable, own-uuid rollback held.

Does not holding in (b) let a server with writes of its own go back to replicating? Yes:
- An earlier run sent `SET PERSIST read_only = OFF` and mysqld restarted with it in flight.
- MySQL changes the global value before it writes `mysqld-auto.cnf` (`promote_open.go:127-129`), so writes may have been open in memory.
- That run settled as read-only (`:157-163`) and held (opening) with its marker.
- The replica channel starts with MySQL (comment, `promote.go:470-475`), so the next run finds replication running, with a marker.
- Following R53's letter there, the rollback would clear the marker and run `START REPLICA` on a server that may hold its own writes.

bd31786 prevents this. Its cost is a needless hold after an agent crash in the narrow window between `writeOpeningConn` and `STOP REPLICA` (`promote.go:600-608`). After that crash replication still runs and no write was ever sent. I judge the extension justified. It only adds holds, and the controller should accept it.

**2. Error packet with `read_only` still ON.**
- Path: `promote_open.go:143-154` → `restore` → hold, because `opening` is set.
- The state looks like (c) in answer 1: flags ON/ON, marker kept, replication fully stopped (`STOP REPLICA` at `promote.go:607`). The panel shows "Berhenti", and the only exit named is the administrator. No button and no command works.
- An error packet with `read_only` reading ON means the statement changed nothing, because MySQL sets the value before the file write that can fail. Writes could have been open only if another session set `read_only` back ON between the error and the read in `answeredWritable` (`:230-238`), a window of milliseconds.
- So holding there is conservative, not required for safety in practice. In that theoretical case, not holding would restart replication on a server that took writes.
- The cost is a former master whose first write-opening statement gets an error packet that changes nothing (a missing privilege, for example). It is stranded as in 1. It was also held at fb18c85.
- This is a decision for the controller (the implementer's concern 2), not a defect of the fix.

**3. B1 interleavings.** `Cancel` checks the store at `runner.go:1350-1359`; `launch` cancels the context and queues the cancel action (`:533-537`). The goroutine's last stored state decides:

| # | When Cancel lands | How the job ends |
|---|---|---|
| (i) | Check and cancel both before `markPromoteSending` (`agentjob.go:95-105`) | `run` returns on `ctx.Err()` (`runner.go:2053`), `cancelJob` reads "not sent": canceled, `promoteUndo`, one unlock. Unchanged. |
| (ii) | Check before, cancel after "sent" is stored, call never leaves | Ends in `endSentPromoteOnCancel`, then the verdict (`promote_sent.go:157-205`). Current agent: `PromoteRequest` false gives `sentOver` → stored not sent, failed, one unlock. Agent without the field: `PromoteUnanswered` is true, so `sentRunning` until the bound → partial, lock kept, promotion partial. Ulangi gives T14b and, after the bound, T13/T13b. |
| (iii) | Command left, the agent job runs | `PromoteRequest` true, or unanswered → partial, lock kept, agent job not canceled. Ulangi reads the candidate. |
| (iv) | Agent refused and its job ended | Either `fail` → `promoteFailed` runs first and the pending cancel finds the job failed or partial (`:1610`, now including partial), or `run` returns on `ctx.Err()` first and `cancelJob` goes to the sent branch. Both give `sentOver` → failed, one unlock. |
| (v) | Check after "sent" is stored | Refused; unchanged. |
| (vi) | Past the point | Partial, Ulangi continues. |
| (vii) | No goroutine | `launch` starts one; same decision from the store. |

Findings across these:
- No interleaving ends a sent or past-point promote "canceled".
- The candidate's agent job is never canceled after the send. `job.cancel` is reached only on the not-sent path (`:1625-1629`).
- The lock is lifted at most once. `promoteUndo` saves `LockTried=false` after it unlocks.
- A lock is never left with no exit: partial always has Ulangi, and P1 points at it.
- Ulangi can finish the promote. The untested case is (ii) with an old agent: it ends partial until `promoteUnansweredBound`, the existing rule for a lost answer, and then T13/T13b. Nothing new is stuck.
- Not checked here: the race in which the in-flight `mysql.promote` reaches the agent after `mysql.status` was answered. It belongs to the pre-existing `PromoteRequest` design.

**4. B2.**
- A promote job is superseded by a newer promote job of its topology (`runner.go:1244-1250`), a deleted old-master server (`:1262-1264`), or `promoteSupersededBy` (`promote.go` panel `:1115-1146`: a newer promotion row, a deleted topology, a changed master, or before the point a candidate that is no longer a replica of the topology).
- None of these is another job kind.
- A newer promotion row is created only by `StartPromote` (`:213-216`), after `promoteRefusals` refused while the latest promotion was running or partial (`promote_refuse.go:228-230`). Refusals create no job row, so a newer promote job cannot exist while this promotion still blocks.
- The rule for every non-promote job is untouched (`runner.go:1251-1255`).
- The deleted-server and changed-topology checks are kept as the brief asked; see Out-of-Scope.

**5. Operator texts added or changed.**
- `. Penyebab pembatalan tercatat di log pekerjaan ini`: true. The cause is logged right before (`promote.go:571`). It is missing from the panel's log only when the agent's events are lost, or when the panel stopped watching (B1 (ii) and (iii)). There the text does not reach the panel either.
- `Promote dibatalkan; replikasi tidak dijalankan kembali[ dan catatan promote dibiarkan].`: true in all three hold states.
- `textOldUnread`: true. Its exit (the administrator) is the R53 residual; see 1.
- Job log `... jadi replikasi dijalankan kembali seperti sebelum promote`: false when the run was trusted through `pre` with replication stopped at the start. That is the planned case `TestPromoteRerunFromHoldWithOldMasterUnreadable/planned` sets up. `START REPLICA` runs replication that was stopped before the run. See New Breakage M-1.
- A2 texts: true; see A2.
- A3 texts: true, and both exits work; see A3.
- B1 `pembatalan datang sesudah perintah promote dikirim ke kandidat; promote tidak dibatalkan`: not true in every state; see M-2.

### New Breakage in the Fix Diff

- **M-1 (Minor).** `internal/agent/drivers/mysql/promote.go:652-656`. The trusted fall-back always runs `START REPLICA`, and its log says "seperti sebelum promote". When `pre` was proved with replication stopped at the start, the log is false and the behaviour differs from R53's "put replication back as it was before the run". `TestPromoteRerunFromHoldWithOldMasterUnreadable/planned` asserts replication running afterwards. The behaviour is safe (`pre` proves nothing own) and makes the candidate eligible again. Fix the log text, or record the deviation in the plan entry 11.
- **M-2 (Minor).** `internal/panel/orchestrator/runner.go:1693`, `:1700-1712`.
  - In interleaving (ii) the command may never have left, so "sesudah perintah promote dikirim ke kandidat" is not established. With `sentOver` the job ends failed, with the lock lifted and the promotion failed, while its error says "promote tidak dibatalkan".
  - In (iv), when `run` returns on `ctx.Err()` before `fail` (`runner.go:2053-2057`), the agent's refusal reason is never logged. The job shows only this text.
  - Suggest "sesudah panel mencatat perintah promote terkirim", and a closing sentence that follows the verdict.
- **M-3 (Minor, test).** No test isolates "replication stopped at the start, no earlier marker". The emergency subtest of `TestPromoteRerunFromHoldWithOldMasterUnreadable` uses `ownTxRig`, which writes a marker (`readonly_rule_test.go:~429`), so it holds on two grounds. Changing `running && !earlier` to `!earlier` would pass every test.

No Critical or Important breakage.

### Out-of-Scope Observations

- The panel's T17 (`promote_unlock.go:92-94`, "Pada tenggat kunci agent master membukanya sendiri bila …") still omits the agent-restart condition. The A2 agent text now states that condition, and T17 wraps it in the same message.
- A partial promote job is still superseded by "server ini sudah dihapus" (`runner.go:1262-1264`) if the dead old master is deleted from the panel. Whether the panel allows that deletion while the promotion is partial was not checked.
- The guard's kept reasons ("sekitar dua menit kemudian, atau promote bisa diulang") still name a retry. This is the implementer's concern 4, already deferred.
- The R53 residual (answers 1 and 2) leaves an emergency topology with no promotable candidate and only "hubungi administrator" as the exit. The controller or owner should confirm it is intended for (b) and the error-packet case.

### Verdict

All findings addressed, no new Critical/Important breakage. Three Minor items: M-1 and M-2 are operator/log texts, M-3 is a test gap. The controller should explicitly accept bd31786's extension (answer 1) and the error-packet hold (answer 2).
