# Deferred minors — plan 5b-3 part A

RECOVERY NOTE (2026-12-02): the list kept for Tasks 1-18b was lost with the workspace. The final whole-branch review must therefore read the whole branch diff on its own account and not treat this list as complete. What is below is what the controller still holds.

## Task 20a
- M1 (WEIGH FIRST): the "master in fact" opening needs only mode=planned from the request and an old master read NoWrites; a lock-master lock or a quarantine under another server is not told apart from this promote's lock.
- M3: the guard returns an error each tick, with no kept event, when the GTID comparison keeps failing; the panel shows nothing for that cause.
- M5: an empty or GTID-less candidate set compares as "nothing own" (the panel requires GTIDs on).
- M-A: lockedVerdict runs before the "replikasi tidak dikonfigurasi" check; a pinned replica with no channel gets an old-master text, or is opened as master in fact when it holds own transactions and is caught up.
- M-C (Task 24): file:line references in the panel's agentPromoteJobBound comment (orchestrator/promote_sent.go) are stale; values unchanged.
- WEIGH FIRST (controller): a failed (not past-point) promote job whose candidate holds own transactions: does the panel (candidate reason "Mempunyai transaksi di luar master", promote_view.go:319) refuse "Ulangi" and a new promote, leaving only the root command? Also: an emergency job past the point whose old master came back and is quarantined under the candidate while the candidate fell back to both-ON without own transactions (rerun answers "masih hidup", then rolls back).
- OWNER (R42): candidateOwnText names `sudo dbpanel agent unlock-master` outside T14t/T14u; spec deviation to confirm.

## Known from earlier tasks (controller's memory; texts imprecise for some flag combinations)
- T24/reasonWritable, T14 for an ON/OFF candidate, T14u, _status.html:34, the replica_unlocked alert, the unlock dialog's "aplikasi bisa menulis lagi".

## From Task 20a round 4 (implementer's concerns, panel side, not changed by the agent task)
- The panel cuts the agent's unlock refusal at 300 characters on the "Buka kunci promote" page; the new `candidateOwnText` is longer, so the root command can be cut there (the job log carries the whole text; the panel's own tail names the command when the candidate reads both flags ON). WEIGH FIRST: is the named exit visible on that page in every state?
- The panel does not show the guard's kept reason; the operator sees the panel's own kept notice, which points at "Buka kunci promote", refused one step later with the true text.
- The guard compares no GTID sets for a listed replica (already a carry-forward to Task 20).
- After the fall-back hold, the text is followed by the cancel's cause in brackets, which in an emergency says the replica was left as it was although the receiver is stopped.
- After the fall-back hold in an emergency the only exit named is the administrator, although `mysql.promote` run again works on the agent: the panel refuses a candidate whose replication reads stopped. Part B / owner: should the panel accept a new emergency promote from that state?
- Withdrawn renewal (R43) stays in history at f236a43 if part B wants a button exit for "not sent, candidate holds own transactions".

## From Task 20a re-review 4 (outside the fix diff)
- O1, WEIGH FIRST: after the fall-back hold in an emergency, `restore` (promote.go, the cause in brackets) appends `oldMasterAlive`, which says "replika ini dibiarkan seperti semula" (false there: replication is stopped and the promote record kept) and "Gunakan promote terencana" (the panel probably refuses it in that state). Same principle as I-A: every sentence the operator reads must be true.
- O5: `lockForPromote` says "master tidak dikunci" (promote_lock.go:184) next to ReadLock's "master tetap dikunci" (promote_files.go:273).
- O6: the first lock's read-then-write gap, unchanged.
- The hold test (`TestPromoteRerunFromHoldWithOldMasterUnreadable`) checks only the start of the error text.

## From Task 19 review
- M1: false T20 warning for stored read_only OFF / super_read_only ON when super_read_only was stored first (repair clears it).
- M2: at a start with read_only OFF and super_read_only ON, T20 says "akan menjadi baca-saja" although MySQL still accepts writes. For the owner's text list (Task 24).
- M3: the pinned-quarantined subtest of TestRestartReadOnlyOnlyOnOpenPinnedMaster does not isolate the role check (StartLock already forces false).
- M4: TestRestartReadOnlyMeasured adds about 150 s and 65 restarts to the short gate; trim to the rows that differ from the aturan awal plus the brief's named rows.
- Not verified: the rule on MySQL other than 8.0.46; the repair dialog's browser flow (second heavy-confirm dialog on one page) — check in Task 24's e2e or by hand.
- Outside the diff, WEIGH FIRST: the agent's promote-lock refusal (pins.go:205-210), shown on a refused repair or unlock, says "Untuk membuka kunci jalankan di server ini: sudo dbpanel agent unlock-master". During a planned promote that is still running, that advice skips the candidate check.

## From Task 20 review
- M1, WEIGH FIRST: `configure.go:230`, the text for an unreadable lock file names no exit when the file is unparsable, too large or not a regular file, and says the server "tetap tidak bisa ditulis", which is false on a writable master with a corrupt lock file.
- M2, WEIGH FIRST: no test checks that `mysql.lockForPromote` writes `ReadableAt` into the lock file (the real-mysqld test builds the lock by hand); dropping the field from `takeLock` would pass every test.
- M3: the configure refusal can race a concurrent `dbpanel agent lock-master` (existing gap of every lift; SUPER-class accounts only).
- M4: addresses per name are not capped at lock time; many addresses can use up the 60 s budget and the refusal then blames unused replicas; the replication credential is offered to every resolved address.
- Outside the diff: `selfQuarantine(ctx, writable, "")` (promote_lock.go:629/881) passes no recorded address, so the quarantined server reads its new source by name.
- R45 item 3 (decided, not built): no GTID comparison for listed replicas in the guard.
- R45 item 1 (part B design item + risk inventory): the guard cannot see a promote in flight on the candidate; two-sided intent protocol proposed.

## From Task 21 review
- Minor-1, WEIGH FIRST: `FollowsOrLocked` (startlock_guard.go) reuses `replicaStatus`, which also reads `performance_schema.replication_applier_filters`; with performance_schema OFF a server that has a replication channel gets no question on unassigned→master (check whether R46(b) now turns that error into a question).
- Minor-2: "(nama host tidak diketahui)" has no P id and its path is untested.
- Minor-3: on unassigned→master `cliMySQLHost` can create the key file (`secrets.LoadOrCreate`) before the question.
- Minor-4: no test for a hung MySQL cut off by the 5 s bound, for pins becoming unreadable during the question, for the host-name fallback.
- Not verified: whether go-sql-driver honours the context during the socket dial and handshake.
- Task 21 re-review: Minor-A a plain new master whose root socket login is refused now sees C5 — Task 24's README must not promise that a fresh master never asks. Minor-B: untested edges of the 5 s limit.

## From Task 22 review
- M-1: after a mid-job `needs_local_approval`, the step error names a code that the end request has just removed (approve then answers with a text that names the form; Ulangi shows a new code).
- M-2: the agent's deferred end (snapshot.go) does not check which approval it removes; a copy job slow to stop after a cancel could wipe a new approval root gave for the next attempt.
- M-3: `dropDatabases` ends the approval only when the drop fails on MySQL, not when it is refused earlier.
- M-4, owner's list / part B: nothing ends the approval when the panel restarts mid-job, or when the agent crashes mid-copy and is offline when the panel's request is sent; the 24 h limit then applies.
- M-5: the `cancelTimeout` bound of the end request is proven only by reading the code.
- Not verified: whether a cancel racing the running step could send the end request twice.
- Task 22 re-review, outside the diff: if a second promotion leaves no topology naming the old master, the rebuild form link disappears and P14/T21 name an exit that is not offered (WEIGH FIRST); if the agent ended the quarantine and the panel lost that answer, the panel still logs T21/P14. No test cancels a rebuild while it waits for approval.

## From Task 24 (implementer's concerns)
- WEIGH FIRST: the agent's unlock refusal for a candidate locked for applications only (read_only ON, super_read_only OFF) ends "… atau ulangi promote ke kandidat itu", a retry the panel refuses while the lock stands (T12b); same principle as R44.
- B1 (spec text) says a planned promote that "gagal sebelum master diganti" checks the Prasyarat list and asks for the password again; the code does that only before mysql.promote is sent. Owner's text list.

## From Task 24 review and re-reviews
- N-5: README "Ulangi promote" state 2, step 1's "lewati ke langkah 4" for a dead host should point at the paragraph about the host coming back.
- N-6: same passage, "kandidat sudah dibuka … tombol itu akan meneruskan promote" is false when the candidate reads `1 0` (Ulangi answers T14 there).
- M-9: Task 24's report gives the Step 4 guard result only in aggregate.
- Owner's list / part B, WEIGH FIRST: after the root exit was used with the candidate's host dead, anyone pressing "Ulangi" on that job once the host boots writable carries the promote on and leaves behind the writes made on the old master since; the README warns, the job page does not. A product guard on that path is a design item. The panel's T14t (spec text) has two weaknesses the README now works around: one read does not prove "will not become master", and "host-nya mati" does not cover a host that died after opening.
- Gate observation: TestE2ERelockAlert red once on c59fe4a (timing: "timed out waiting for master_start_late within one check interval of the relock"); rerun with the final gates.

## From the fix-wave re-review (fb18c85..bd31786) — for part B
- M-1 promote.go ~652: job-log line "seperti sebelum promote" is false when replication was stopped at the start and step 1's comparison made the run trusted; behaviour differs from R53's "as it was" (safe).
- M-2 runner.go ~1693, ~1700: textCancelAfterSend says "dikirim ke kandidat" when the command may never have left, and "promote tidak dibatalkan" on a job that then ends failed; in one race the agent's refusal reason is never logged.
- M-3 test gap: no test isolates "replication stopped, no earlier marker" (ownTxRig always writes a marker); `running && !earlier` → `!earlier` would pass every test.
- Out of scope: panel T17 (promote_unlock.go ~92) leaves out "master's agent was not restarted"; deleting a dead old master makes a partial promote job "superseded"; the guard's kept reasons past the deadline still say "atau promote bisa diulang".
- R56: named exit for a held candidate; T13 names a new emergency promote that the panel refuses for a held candidate.
- B1 case without its own test: "sent" stored, command never left, agent too old to report a pending promote request.
- Test rig: after `killMySQL`, `testmysql` start can fail with "Another process with pid N is using unix socket file" while the killed mysqld is an unreaped zombie (seen once, in `make test` right after a container restart, TestE2EKeptPromoteLockThenUnlockLock). Make the rig wait for the pid to be gone from /proc or remove the stale `mysql.sock.lock` before start.
- Task 25 (rig) Minors: TestRestartRightAfterKill does not assert the zombie state it relies on; clearDeadLock's wait branch and pid-reuse branch have no test; the wait is bounded only by ctx; it relies on /proc status formatting (fails safe).
