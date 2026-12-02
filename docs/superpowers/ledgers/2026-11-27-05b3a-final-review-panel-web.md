# Whole-branch review, plan 5b-3 part A: panel web slice

Range 8caee75..c66b1b9. Slice: `internal/panel/web`, `internal/panel/auth`,
`web/templates`, `web/static`.

What I read: the whole of `final-panel-web.diff` except `web/templates/panduan.html`.
I read every Go file in the diff fully, plus `app.js`, `_confirm.html`, `job_detail.html`, `layout.html`,
`master_detail.html`, `promote.html`, `replica_detail.html`, `server_detail.html`, `servers.html` and
`settings.html`. I sampled `panduan.html` with a keyword search (kata sandi, jendela, Buka kunci promote,
Perbaiki, Stop replika, 10 menit), because it was reviewed sentence by sentence in Task 24.

Across the seam I read the code each finding depends on, from the tree:
`store.ConsumeConfirmation` (via_window clause), `orchestrator/promote_unlock.go` (texts, `UnlockLockError`,
`unlockRefusal`), `orchestrator/prepare_master.go` `masterRestart` and `runner.run` (whether Ulangi carries
an approval), `store/inventory.go` and `runner.inventoryCallCut` (whether `Connected` can go false),
`auth/ratelimit.go` (Allow, Blocked, Fail, room), `panel/servers.go` and `panel.go` (`DeviceKey`, epoch
validator), the router's route list and `SecurityHeaders`, `_status.html:34` and `_gate.html` `backup-ack`.
I ran no tests.

## Strengths

- **The window is enforced in one place.** A window token is marked `via_window` in the store row. Heavy consumers
  pass `allowWindow=false` into the same SQL `UPDATE`, which refuses the token and leaves it unused
  (`handlers_confirm.go` `consumeConfirm`, `store.ConsumeConfirmation`). I grepped every `requireConfirm*` call:
  only the six light actions and the master-restart approval use `requireConfirmLight`. Every heavy action
  uses `requireConfirm` or `requireConfirmToken`: Resync, Lepas, Buka kunci master and its repair, promote,
  certificates, salvage, rebuild, delete, Siapkan ulang, and Setujui/Ulangi that need a confirmation.
- **The window opens only with the password.** `Sessions.Create` opens it at login and `MarkVerified` reopens
  it after a right password in `/confirm`; nothing else touches `verified`. `WindowOpen` writes nothing.
  `Get` extends the session but not the window. `WindowOpen` also rejects expired and invalidated sessions, so
  logout (`Delete`), session expiry, a panel restart (sessions are in memory) and `reset-password` (validator)
  all end it. The window is per session token, so another session of the same user cannot use it.
- **Job tokens are judged when used, not when issued.** `confirmedJobAction` reads `NeedsConfirm` at post
  time. The master-restart approval is light, but it never sets `JobAck.Confirmed`, so a job that became
  heavy in between is refused by the orchestrator. Ulangi of `prepare_master` re-runs `masterRestart` with
  `approved=false` (`runner.run` passes `approved` only for `actApprove`), so the restart cannot be reached
  through a token-less Ulangi.
- **Re-pairing.** The command appears only in the answer to the POST that created the token. A GET shows T3b,
  and the server list never builds the command. Every response gets `Cache-Control: no-store` from
  `SecurityHeaders`. The paired/unpaired race is re-read once, and the unpaired-to-paired direction asks for
  the light token, so it fails closed.
- **Login limiter.** The device-cookie path never touches the address limiter, the username limiter or
  `loginSem`. Slots are reserved before bcrypt and refunded when the check never runs. The total per cookie
  spares pairs that have already succeeded. The cookie is `__Host-`, HMAC-signed, checked against the typed
  name and the reset epoch, and the password is still checked. The confirm budget is keyed on the session
  hash, so wrong logins from outside never refuse a logged-in admin.
- **Agent text.** T18 and `QuarantineAttempt` are labelled "(bukan dari panel)", bounded with `AgentText`
  and escaped. `flashBanner` links a job only when the id matches `jobIDPattern` and appears in the text,
  and it splits the text without `template.HTML`. `teksKonfirmasi` puts typed values in through
  `x-text`, with a function replacer, so `$&` stays literal. No inline script, inline style or
  `template.HTML` was added. The new Alpine bindings are getters, which the CSP build accepts. Every new POST
  route goes through `authedPost` (login, same origin, form limit), and `SecurityHeaders` wraps the whole mux.
- **Warnings from live reports only.** T20 needs `StatusHealthy`, a snapshot with `RestartReadOnly`, and
  `monitor.Live` (online, not backlog or restored, fresh). An agent without the field shows nothing.
  `Locked` (Buka kunci master, Buka kunci promote) and `Healthy` (repair) cannot both hold, so the two heavy
  dialogs on the master page never render together.
- **Each template matches its handler.** `ApproveLight` and the handler's light branch use the same three
  conditions. The `PromoteRetry` form posts `backup_ack` (the gate reads it) with a heavy
  `job_retry:<id>` token. The Hubungkan MySQL dialog appears only on `Inventory.Connected`, the same test
  as the handler, and `Connected` is never set back to false (`inventoryCallCut`). The Telegram dialog's
  `data-confirm-when-changed` uses the same rule as `telegramChange`. When the form already differs from
  what is stored (`TelegramChanged`), the dialog opens on every save.

## Issues

### Critical

None found.

### Important

None found.

### Minor

**M1. The light dialog's heading says "with password" when no password is asked.**
`web/templates/_confirm.html:20`. The heading is always "Konfirmasi dengan kata sandi". With the
window open, a light button (Stop replika, Simpan alamat, Buat token baru, Setujui restart, Telegram)
opens the dialog without a password field (`passwordClass` hides it), and pressing Konfirmasi sends no
password. The operator reads a sentence that is false on that screen, and may wonder whether the
action was confirmed at all. Fix: bind the heading with `x-text`, using e.g. "Konfirmasi" while
`!askPassword` and the current heading otherwise.
This is new text and needs a P id.

**M2. T14 on the master page claims something the page never checked.**
`internal/panel/web/handlers_mysql.go:670` (`sentLockText`), shown at `master_detail.html` `data-promote-sent`. The page shows
`PromoteSentError{Code: PromoteSentUnreadable}`, which reads "Kandidat %s belum bisa dibaca …",
whenever the master reads Terkunci and the newest lock record's job was sent. The master page never reads
the candidate. If the candidate is connected and readable, the sentence is false, and the exit it names
("Ulangi … sesudah agent kandidat tersambung") is already available. The job link next to it leads to the
right place, and T14t is worded as a condition, so nobody is misled into the root command. Spec 5.2 asks
for "T14 dengan ekornya" on this page, so this goes to the owner's text list: a variant whose first
sentence speaks of the job ("perintah promote sudah dikirim; buka pekerjaannya") would be true in every
state that reaches it.

**M3. The audit page shows four new confirmation actions and the `window` key raw.**
`internal/panel/web/audit_summary.go:92`. `confirmActionLabels` has no entry for `repair_token`,
`connect_mysql`, `stop_replica` or `telegram_settings`. `prepare_master` and `master_source` happen to get
labels through `auditActionLabels`. A `confirm_issued` row for those four reads "tindakan: repair_token".
The detail key `window` added at `handlers_confirm.go:197` has no `auditDetailFields` entry either, so it
shows as English "window: true". These rows are exactly the ones an admin scans to see what a stolen
session did inside the window. Fix: add the four labels, and add `{"window", "lewat jendela kata sandi", sumFlag}`.

**M4. The device cookie is never renewed.**
`internal/panel/web/handlers_auth.go:103` (issued only on a login without a valid cookie), with
`deviceLogin` at line 135. A browser that logs in every day keeps the first cookie. Exactly one year
later `ParseDevice` rejects it, and the next login takes the cookieless path, which is the one an outside
flood can lock (B2). Spec 5.1 only fixes the lifetime at one year, so this is a reasonable expectation
rather than a written rule. The admin is only hurt if an attack is running at that moment. Fix:
re-issue the cookie with the same ID on a successful device login once it is older than, say, 30 days.
The pair and total limiters key on the ID, so they are not affected.

**M5. A refused confirmation on Settings throws away the operator's edits.**
`internal/panel/web/handlers_confirm.go:329`. `confirmRefused` re-renders the settings from the store
(`renderStoredSettings`), so a Telegram save refused with 403 loses every field the operator typed. This
happens when the token expired (2 minutes), or when another session changed the chat id or the kinds
between page load and save (the browser saw no change, the panel sees one). Cosmetic: nothing unsafe
happens, but the operator must type everything again without being told why the fields reverted. Fix: in
`saveSettings`, render the posted form (`renderSettings(w, r, 403, f, saved, msgConfirmInvalid)`) when the
light token is refused, as the master-address and connect handlers already do for their own forms.

**M6. T3b gives a time without a date.**
`internal/panel/web/handlers_servers.go:46`. `repairActiveText` formats `15:04` only. New re-pairing tokens
last 15 minutes, so this is fine for them. A paired server that still holds a 24-hour token made before
the upgrade (it stays active, 5.12) shows "aktif sampai pukul 09:12", which reads as today when it may mean
tomorrow. Cosmetic. Fix: add the date when it is not today, as `quarantineAttemptText` already does.

## Triage of the deferred list (this slice)

- **Task 20a r4: the panel cuts the agent's unlock refusal at 300 characters (WEIGH FIRST). Can wait.**
  The cut applies only to the labelled agent words (`AgentQuote`, `maxAgentQuote`). The panel's own tail
  always follows, chosen from state and never from the agent's words (`unlockRefusal`):
  - T11 names `sudo dbpanel agent unlock-master` with its condition;
  - T11b does the same;
  - T11d names the Master lama box;
  - T11c names "kunci lagi di halaman replikanya, lalu tekan tombol ini lagi".

  So a named exit is visible in every code. The one indirect path is T11c for a candidate reading `1 0`
  that holds its own transactions. Relock gives `1 1`, and the next press then answers T11 with the root
  command, so that is two steps, both shown. I did not prove that "Kunci kembali" is offered on that
  candidate's replica page in that state: `CanRelock` needs `LockLost` and a controllable replica row.
  Worth one e2e assertion in part B.
- **Task 20a r4: the panel does not show the guard's kept reason. Can wait.** The panel's kept notice
  points at "Buka kunci promote", and that button's refusal carries the true text one step later. No
  sentence is false.
- **Task 20a r4: after the fall-back hold in an emergency the only exit named is the administrator. Can
  wait (part B / owner).** This is a design question about accepting a new emergency promote; no web code
  is wrong.
- **Known texts: `reasonWritable`, `_status.html:34`, the unlock dialog's "aplikasi bisa menulis lagi".
  Can wait (owner's text list).** For `read_only ON, super_read_only OFF`, "super_read_only mati … aplikasi
  bisa menulis" is true only for SUPER accounts. The unlock dialog's sentence is true after the unlock,
  which stores both flags OFF. No exit is wrong.
- **Task 19 M1 and M2 (T20 for stored flag orders). Can wait.** A false T20 leads only to the repair,
  which is harmless (same as Buka kunci master, refused under a promote lock).
- **Task 19 "not verified: the repair dialog's browser flow". Can wait.** `modal-unlock` and
  `modal-repair` are mutually exclusive (Locked vs Healthy), both use the one shared `confirmModal` in the
  same way, and the HTML is unit-tested (`web_mysql_test.go:366-409`). A Chromium run would still be cheap.
- **Task 22 re-review: after a second promotion the rebuild link disappears and P14/T21 name an exit
  that is not offered (WEIGH FIRST). Can wait.** P14 and T21 are job log lines written when the attempt
  ends. Once the topology is superseded, the job page shows `Superseded` with its reason, and the Master
  lama box offers T6 and Hapus. The page tells the truth, and only the older log line is stale.
- **Task 24 owner's item: anyone pressing "Ulangi" after the root exit with the candidate host coming back
  writable (WEIGH FIRST). Can wait (part B design), but it is the most serious item here.** The job page
  offers a token-less "Ulangi" on a sent promote, which the constraints require (no gate or password after
  the point). I see no web-only fix that keeps that constraint. README warns. A job-page note in part B,
  shown while the master has been opened since the job was sent, would close it.
- **B1 vs code: the guide says Ulangi asks for the password "sebelum master diganti", but the code asks only
  before `mysql.promote` is sent. Can wait (owner's text list).** In the sent-not-switched state the operator
  expects a password prompt and does not get one. Nothing unsafe follows.
- **Task 24: the agent's unlock refusal for a `1 0` candidate ends "… atau ulangi promote ke kandidat
  itu" (WEIGH FIRST). Can wait.** It is labelled agent text. The panel's T11c tail after it gives the exit
  that works.
- **Task 20a M-C (stale comment), R42 (agent text naming `unlock-master`), O1, O5, O6.** These are in the
  orchestrator or agent slices. In this slice they only appear as labelled agent text.

None of the deferred items in this slice needs fixing before merge.

## Declined to judge

- Light actions open to a stolen session inside the 10-minute window, including the re-pairing token (a
  new agent receives the server's secrets). Spec 5.1 and section 8 accept this, and B6 says it.
- "Buka kunci promote" with no token or password (one click). Spec 5.2 decides it, and the agent checks
  the candidate.
- Start replika, Kunci kembali, Batalkan, Sudah saya alihkan, senyap and the other settings asking for
  nothing. These are spec 5.1 table rows.
- Changing alert thresholds (e.g. a very high lag threshold) as a way to silence alerts without a
  confirmation. Spec 5.1 limits T31 to the bot token, the chat id and kinds turned off.
- Wrong passwords at `/confirm` counting against the username limit, so a stolen session can hold off
  cookieless logins. Spec 5.1 keeps this on purpose.
- Filling `DevicePairLimiter`'s 10,000 keys with one stolen cookie from many addresses, through attempts
  refunded as "busy". In practice the total of 20 per cookie stops it first (new pairs short-circuit on
  `totalUsed`), and "busy" refunds need slots held by the thief's own counted checks. This is outside the
  spec's stated edges and not reachable at a useful rate.
- Login with a valid device cookie for another username: it falls to the cookieless path and replaces the
  cookie (one user per browser). The spec is silent, and nothing is lost but the old exemption.
- Window tokens issued for any `job_retry:<id>` and `job_approve:<id>` without checking that the job exists
  or is light. The spec says the consumer decides, and the store refuses them on heavy paths.
- The global hook variable `beforeCreatePairToken` in production code is a style question, not behaviour.
- The README text itself, which I was told not to re-read.

## Assessment

**Ready to merge: Yes.**

The confirmation rules hold under the trust model:
- no heavy action takes a window token;
- nothing opens or extends the window without the password;
- the window ends on logout, session end, restart and `reset-password`;
- the device-cookie limiter keeps outside traffic off the admin's budgets.

The six Minor findings are text and UX polish that can follow in part B.
