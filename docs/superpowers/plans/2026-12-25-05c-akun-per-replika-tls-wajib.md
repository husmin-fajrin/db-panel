# Rencana 5c: Per-Replica Replication Accounts and Mandatory Certificate Verification — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give every replica its own replication account that works only from that replica's IP address and disappears when the replica is detached or deleted, and never let a password, data or binlog flow to a MySQL server whose certificate was not verified, without adding a step to an honest panel flow.

**Architecture:** The agent on the master creates and drops narrowly shaped accounts (`dbpanel_r<id>_<hex>@'<IP>'`, a per-CLONE `dbpanel_klon_<hex>@'<IP>'`, and one shared login `dbpanel_cek@'%'` without any privilege), and every agent refuses an unverified connection by itself. The panel records each account in `replica_accounts` *before* it exists in MySQL and derives what is still owed by comparing each row with the topology's current master, so half-done states, dead servers and promotions settle through one debt rule. Jobs install certificates themselves, prove the new account can log in before any data is deleted, and fail closed.

**Tech Stack:** Go 1.26, `CGO_ENABLED=0`, no new dependencies; SQLite panel store; MySQL 8.0.46 test servers through `internal/agent/drivers/mysql/testmysql`; panel end-to-end tests in `internal/panel/e2e_*_test.go`; server-rendered templates in `web/templates`.

**Spec:** docs/superpowers/specs/2026-12-24-rencana-5c-akun-per-replika-tls-wajib-design.md (the owner chose option A for T1, T2 and T3; all three are binding)

Path short forms used below: `A/` = `internal/agent/drivers/mysql/`, `P/` = `internal/panel/orchestrator/`, `S/` = `internal/panel/store/`, `H/` = `internal/panel/web/`, `W/` = `web/templates/`.

## Global Constraints

**Never outcomes**
- Two masters taking writes; writes on a locked or quarantined master; lost or diverged data; a master left read-only with no working button or command; a half-done promote that cannot be finished; a hidden failed put-back; operator text that is false in a reachable state or names an exit that does not exist; a new step or refusal in an honest panel flow beyond those the spec lists.
- Unreadable is never none: a read that fails is an error or "unknown", never "there is no account / no debt / no session / no certificate".
- Never lift `super_read_only` on a locked or quarantined master to manage accounts. A quarantined server's accounts are not touched outside a root-approved rebuild.
- The panel never tells an agent to forget a replica; `forget-replica` belongs to root.
- No fallback to a shared replication account or to an unverified connection, in any branch, for any version mix.

**Agent rules**
- Lock order: muatBukaMu → promoteMu → unlock sign/lift lock → flock → Pins.mu. `d.replUserMu` is taken after promoteMu and before the lift lock when both are held. `d.channelMu` (channel changes: `mysql.setReplicationAccount`, `mysql.stopReplica`, `mysql.setReplicationFilter`, `mysql.resetReplica`) is taken after promoteMu and before `d.replUserMu`.
- Rule S: every statement that can wait on a MySQL lock (all `CREATE USER`, `GRANT`, `DROP USER`, `CHANGE REPLICATION SOURCE`, `SET GLOBAL read_only…`) goes through `boundedExec`/`boundedDBExec` (`A/bounded.go`); every statement on a read-only server that needs the lift goes through `liftedWrite` or an existing lift hold.
- These scan tests stay green, untagged and with `-tags legacy62test`: `go test ./internal/agent/drivers/mysql/ -run 'TestQueueableStatementsOnlyThroughHelpers$|TestBoundedSitesUseBoundedExec$|TestEveryLiftSiteUsesLiftedWrite$' -count=1`
- **Command tables.** Whoever registers, renames or removes a `mysql.*` command updates every table in the same task: `panelCommandTable` and the `params` map of `TestNoPanelCommandStopsPinnedMaster` (both in `A/panel_commands_table_test.go`; a new row says `noEvidenceTouched` or `needsOtherRole` and no `send`), `registryParams` and, for a command that needs a channel, `needsChannel` (both in `A/load_rule_test.go`), `protectedCases` (`A/strict_test.go`) for a protected command, and `masterRefused`, `masterRefusalWant` and `p101` (`A/pins_test.go`) for a command or text of the P101 refusal. Parameters in these tables must pass the command's own validation. The proof, called **the table tests** below: `go test ./internal/agent/ -run '^TestEveryRegisteredCommandClassified$' -count=1` and `real ./internal/agent/drivers/mysql/ TestPanelCommandTableKeepsEvidence TestNoPanelCommandStopsPinnedMaster TestEveryRegisteredCommandLoadsOnlyThroughTheRule TestQuarantinedStrictModeRefusesProtected TestMasterRefusesDestructiveCommands TestMasterRefusalVariants`.
- Every new command is registered, has an entry in `strictCommands` (`A/strict.go`), a rule in `refusedByRole` (`A/pins.go`) where a role restricts it, and an entry in the list of `TestChannelCommandsListedOrNeedChannel` when it sends `CHANGE REPLICATION SOURCE` or `START REPLICA`.
- An existing account is never altered. `GRANT` is never sent on its own: on every master it directly follows `CREATE USER IF NOT EXISTS` for the same name. Every drop is `DROP USER IF EXISTS`.
- New proto fields are optional (`omitempty`); an unknown command answers `proto.CodeUnknownCommand`.

**Secrets**
- Passwords are never logged, never in job logs, audit, errors or URLs, never returned to the browser. Statements that carry a password are never put in an error.
- Passwords come from `newReplPassword()` (`P/prepare_master.go`, 24 characters) and are sealed with the panel's secret box like the topology password.

**Operator text**
- Indonesian, plain words. Texts with an id in a task are used exactly, character for character; `%s` are the panel's or agent's fills. Agent words are shown under the existing label "Pesan dari agent". A text you add beyond the plan gets the next free P id (from **P575** on; this plan itself adds P564 to P574), is listed in your report, and must be true in every state in which it can appear.
- Every new text constant carries its id in the comment above it (`// textXxx is P534.`), is quoted in README.md, and in `web/templates/panduan.html` where `internal/panel/web/guide_readme_test.go` requires it. No plan id may appear in a template (`TestNoPlanIDInTemplates`).
- README/Panduan edits belong to the task that changes the behaviour; Task 21 only checks what is left.

**Tests**
- Test first: write the test, see it fail for the right reason, then write the code.
- Real-mysqld tests (MySQL 8.0.46 at `/usr/sbin/mysqld` only): one named top-level test per process, each under the shared lock. The controller gives the value of `MYSQLD_LOCK` at dispatch. The run steps use these two shell helpers; define them in the same command that uses them:

```sh
real()    { pkg=$1; shift; [ $# -gt 0 ] || return 1; for t in "$@"; do flock "$MYSQLD_LOCK" go test "$pkg" -run "^$t\$" -count=1 -timeout 10m || return 1; done; }
realall() { real "$1" $(go test -list "$2" "$1" | grep '^Test'); }   # every top-level test matching a pattern, one process each
```

- "no tests to run" in the output is a failure. Foreground only, at most 10 minutes per command: split a longer list over several commands. Never `pkill`/`killall`; never kill a process you did not start.
- Never run the whole of `internal/agent`, `internal/agent/drivers/mysql` or `internal/panel` without the helpers: all three start mysqld. `go test -short ./internal/panel/...` skips the end-to-end tests and is the unit run for the panel; `-short` does not skip mysqld in the two agent packages, so their fake-only tests are run by name.
- Panel packages: focused tests first, then the whole of each touched package once with `-short` and without `-race`, then your new tests with `-race`. gofmt and `go vet` clean.
- A test that is renamed or moved to a new account name keeps its intent and its assertions.

**Process**
- Run `graphify query "<question>"` before the first grep or source read for a codebase question; `graphify update .` after code changes.
- Commit messages in English. No model names, agent ids, session links or scratch paths in any repo file.
- One CHANGELOG version per finished task, starting at 0.2.134 for Task 1. The controller writes the CHANGELOG rows; tasks do not touch `CHANGELOG.md`.
- Tasks 3 to 19 ship in one release. Between them the tree builds and is green, but no intermediate state is installable.
- Measured answers live in `docs/superpowers/ledgers/2026-12-25-05c-measurements.md`. Read the row a task names before writing its code. If the ledger's answer is neither of the two the plan handles, stop and report BLOCKED.

## Review Focus

1. **A replica behind NAT or with two addresses.** The master sees another address than the replica believes. The login test must fail *before* any data is deleted and P534 must name both addresses. Pinned by `TestCreateReplicaLoginTestFailsBeforeAnythingDestroyed` (Task 11).
2. **The replica's address changed, then a promote runs before the repair button is pressed.** The replica must not look like a healthy candidate, and afterwards **Arahkan sekarang** must create an account at the *new* address on the *new* master. Pinned by `TestRepointAfterAddressChangeMakesNewAccountOnNewMaster` and `TestReplicaWith1045IsNotAHealthyCandidate` (Task 12).
3. **Emergency promote to a partial or lagging replica.** Other replicas' accounts are missing, or dropped ones are back. Every replica must connect without an operator step, and the replicated `CREATE USER` must not stop a full replica. Pinned by `TestDebtsReviveAfterSwapMaster` (Task 9), `TestRepointCreatesMissingAccountsOnPartialMaster` (Task 12) and `TestE2E5cEmergencyPromoteToPartial` (Task 20).
4. **A dead replica is detached while the master is dead too.** The detach succeeds, the account is a recorded debt, it and its sessions really go once the master *or its successor* connects, and the detached server finishes its release and never becomes writable. Pinned by `TestDetachBothDead` and `TestReleaseDebtNeverTouchesAnotherRole` (Task 13).
5. **An old replica address is reused by another MySQL server.** It is still in the master's replica list, refuses the login and blocks a promote. The text must lead to `forget-replica` with the right address. Pinned by `TestListedAddressReusedNamesForgetReplica` (Task 16) and the `menolak login pemeriksaan` row of `TestUnansweredVerdicts` (Task 19).

---

## File Structure

**Created**

| File | Responsibility |
|---|---|
| `docs/superpowers/ledgers/2026-12-25-05c-measurements.md` | the recorded answers to U-1 … U-14 |
| `A/account_measure_test.go`, `A/account_measure2_test.go` | the measurements, kept as regression guards |
| `A/replica_account.go` (+ `_test.go`, `_real_test.go`) | `mysql.ensureReplicaAccount`, `dropReplicaAccount`, `replicaAccounts` |
| `A/source_login.go` (+ tests) | `mysql.testSourceLogin` |
| `A/replication_account.go` (+ tests) | `mysql.setReplicationAccount` |
| `A/copy_accounts.go` (+ tests) | account cleanup before the first copy of a partial replica |
| `A/check_account.go` (+ tests) | `mysql.ensureCheckAccount` |
| `A/promote_unanswered.go` (+ tests) | replicas that did not answer when the lock was set |
| `internal/proto/accounts.go` | parameter and result types of the new commands, fixed phrases |
| `S/migrations/0019_replica_accounts.sql`, `S/replica_accounts.go` (+ test) | account rows and debts |
| `P/accounts.go` (+ test) | the panel's one account service: find address, create, prove, ensure, drop, pay debts |
| `P/account_texts.go` | panel text builders of P530–P574 |
| `P/release_debt.go` (+ test) | finishing the release of a replica detached while unreachable |
| `P/replica_address.go` (+ test) | following a replica's changed address: panel record, certificate, audit |
| `P/repair_link.go` (+ test) | the job behind **Perbaiki sambungan replikasi** |
| `internal/panel/e2e_5c_test.go` | end-to-end proof |
| `internal/panel/source_guard_5c_test.go` | source scan guards |

**Modified (main ones)**: `A/users.go`, `A/pins.go`, `A/strict.go`, `A/repoint.go`, `A/peer.go`, `A/clone.go`, `A/dump.go`, `A/preflight.go`, `A/connections.go`, `A/promote*.go`, `A/lifted.go`; `internal/agent/cli_unlock_*.go`; `internal/proto/mysql.go`; `P/prepare_master.go`, `P/create_replica.go`, `P/snapshot.go`, `P/change_databases.go`, `P/tls.go`, `P/promote.go`, `P/controls.go`, `P/runner.go`, `P/gate.go`, `P/request_waits.go`; `H/router.go`, `H/handlers_*.go`; `W/master_detail.html`, `W/replica_detail.html`, `W/server_detail.html`, `W/panduan.html`; `README.md`; `internal/panel/agentapi/ws.go`, `internal/panel/listener_impl.go`; `docs/superpowers/security/2026-11-10-inventaris-risiko.md`.

---

### Task 1: Test rig on a real address, and measurements U-1, U-2, U-3, U-6, U-7, U-11

Tests only; no product code. The accounts of this plan are refused for loopback addresses, and every test server today binds and is addressed as 127.0.0.1, so the rig gets a real address first.

**Files:**
- Modify: `A/testmysql/instance.go` (new option and helper), `A/testmysql/instance_test.go`, `internal/panel/e2e_helpers_test.go`, and the e2e files that assert `"127.0.0.1"` as an address
- Create: `A/account_measure_test.go`, `docs/superpowers/ledgers/2026-12-25-05c-measurements.md`

**Interfaces:**
- Produces: `testmysql.Options.BindHostIP bool` (bind-address becomes `127.0.0.1,<HostIP>`); `func testmysql.HostIP(t testing.TB) string` (first non-loopback IPv4 address of an interface that is up; `t.Fatal("this test needs a non-loopback IPv4 address")` when there is none, never a skip); `func testmysql.DialFrom(localIP string) func(ctx context.Context, addr string) (net.Conn, error)` for `mysql.RegisterDialContext`; e2e `(n *e2eNode) addr()` returns `HostIP:port`.

- [ ] Step: write `TestBindHostIP` in `A/testmysql/instance_test.go`: start with `Options{BindHostIP: true}`, then assert that TCP to `127.0.0.1:Port` and `HostIP(t):Port` both answer, and that a connection through `DialFrom("127.0.0.2")` to `HostIP(t):Port` as a `'%'` account reports `127.0.0.2` in `SELECT USER()` (with `skip_name_resolve=ON`).
- [ ] Step: `flock "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/testmysql/ -run TestBindHostIP -count=1` — expect a compile failure (`BindHostIP` undefined). Implement; run again, expect PASS.
- [ ] Step: move the panel e2e rig to the real address: nodes start with `BindHostIP: true`; `pairE2EAgent` calls the store's existing `MarkPaired` again with the same certificate serial and address `testmysql.HostIP(t)`, so the panel records that address; adjust assertions that hard-code 127.0.0.1. Keep every test's intent. Prove with `real ./internal/panel/ TestE2ECreateReplica TestE2EPromotePlanned` and `realall ./internal/panel/ '^TestE2ESelective'`; expected PASS.
- [ ] Step: write `TestAccountMeasurements` in `A/account_measure_test.go` in the style of `TestClaimMeasurements` (`A/claim_measure_test.go`): one subtest per row, each asserts the measured answer so that a later MySQL release that differs fails, and the header comment records the date, the exact mysqld build and the answers. Real servers: M (master), F (full replica), Pa (replica with `REPLICATE_WILD_DO_TABLE=('db.%')`), all with GTID.

| Row | Experiment | Answer → what follows | Stop |
|---|---|---|---|
| U-1 | On M: `CREATE USER IF NOT EXISTS`, `GRANT REPLICATION SLAVE`, `DROP USER IF EXISTS`, each separately, plus `GRANT` for a user that Pa lacks. After each: is the user on Pa, is Pa's SQL thread running, `Last_SQL_Errno`. | All skipped → Tasks 7, 16 create the check login locally on partial replicas. All applied → same code (every create checks first, every drop is `IF EXISTS`); in Task 7's table the other replicas' accounts are then also present on a partial replica, so `TestPartialFirstCopyCleansAccounts` checks them right after the load, before replication starts. | **STOP, back to the designer**, when only some are skipped (a lone `GRANT` applied without its `CREATE USER` kills the SQL thread) |
| U-2 | Account with `REQUIRE SSL` and no grant, from another connection over TCP: read `@@global.server_uuid`, `read_only`, `super_read_only`, `gtid_executed`, `IS_USED_LOCK`, `IS_FREE_LOCK`, `GET_LOCK`, `RELEASE_LOCK`, `SHOW GRANTS`, all statements `readPeerWith`, `readMarkedOn` and the claim session send (run the real `mysql.ReadPeer` and the claim helpers with it). Then the refusals: `SELECT` from a user table, `mysqldump`, `COM_REGISTER_SLAVE`+`COM_BINLOG_DUMP_GTID` (a real replica configured with it), `CLONE INSTANCE FROM`. Record each errno. | Works and refused → Task 16 as written. | **STOP, T1 returns to the owner**, when a needed read fails or any refusal is accepted |
| U-3 | Replication with GTID auto-position using an account holding only `REPLICATION SLAVE`; CLONE from a donor account holding only `BACKUP_ADMIN`. | Enough → Tasks 3, 4. If CLONE needs more, the missing privilege is added to `cloneGrants` (Task 4) only. | **STOP** when `REPLICATION SLAVE` alone is not enough for replication |
| U-6 | With `skip_name_resolve` OFF and ON: does an account `@'<HostIP>'` log in; what does `USER()` return, also for an address whose reverse lookup gives a name (add a name for HostIP through a resolver the test controls; if that is not possible without editing the machine, record "not measurable here" and measure only the IP form). | IP accounts match in both modes → Tasks 5, 9 as written. | If an IP account does not match with name lookup on: Task 9 uses only `local_addr`, and the login test decides; report it |
| U-7 | Accounts `@'::1'`, `@'<IPv6>'` in short, long and upper-case form and `@'::ffff:<IPv4>'`; which client addresses match; what `mysql.user.host` stores. | One canonical form matches → Task 3 stores `netip.Addr.String()` after `Unmap()`. | — (No match for mixed form: `Unmap()` already writes it as IPv4) |
| U-11 | Create `u@ip` on M and let F have it already (created with `sql_log_bin=0`); then `CREATE USER IF NOT EXISTS` and `GRANT` on M. Is F's SQL thread running, is F's password unchanged, does F get an errant GTID? | SQL thread runs → Task 12 creates accounts on a new master with the binary log on. SQL thread stops → Task 3 runs the two statements with `sql_log_bin=0` whenever `EnsureReplicaAccountParams.Local` is set, and Task 12 sets it; add that field only in this case. | — |

- [ ] Step: `flock "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/ -run 'TestAccountMeasurements$' -count=1 -v`; write the ledger in Indonesian in the style of `docs/superpowers/ledgers/2026-11-14-05b2a-measurements-2.md`: sections "Lingkungan dan cara", then one section per U-number with the statements, the literal output that matters, the answer, and "Akibat bagi rencana" naming the tasks above.
- [ ] Step: commit `test: real-address rig and account measurements U-1..U-3, U-6, U-7, U-11`.

### Task 2: Measurements U-4, U-5, U-8, U-9, U-10, U-12, U-13, U-14

**Files:** Create: `A/account_measure2_test.go`. Modify: `docs/superpowers/ledgers/2026-12-25-05c-measurements.md`.

**Interfaces:** Consumes: `testmysql.Options.BindHostIP`, `HostIP`, `DialFrom`. Produces: the ledger rows Tasks 3, 4, 6, 7, 10 and 11 cite.

- [ ] Step: write `TestAccountMeasurements2`, one subtest per row, same style and header record as Task 1:

| Row | Experiment | Answer → what follows |
|---|---|---|
| U-4 | Replica with the SQL thread held behind (`SOURCE_DELAY` or a table lock) and at least 100 fetched, unapplied transactions. `STOP REPLICA IO_THREAD`; `CHANGE REPLICATION SOURCE TO SOURCE_USER, SOURCE_PASSWORD, SOURCE_SSL, SOURCE_SSL_CA, SOURCE_SSL_VERIFY_SERVER_CERT` without host and port, SQL thread running. Compare the relay log files, `Relay_Log_File/Pos`, `Retrieved_Gtid_Set` and the final data after the master has purged those binlogs. | Relay log kept → Task 6 variant A. Refused or purged → Task 6 variant B (wait until the retrieved set is applied, then stop both threads). |
| U-5 | Binlog Dump running; `DROP USER`; is the session alive after 5 s and does it still send new transactions; `KILL <id>`; which errno does the reconnect give. | Alive, ends with `KILL`, 1045 → Task 3 order (drop, then kill). Ends by itself → `KILL` is still sent; Task 3 unchanged. |
| U-8 | Another session holds `LOCK INSTANCE FOR BACKUP`; run `CREATE USER`, `GRANT`, `DROP USER` with `lock_wait_timeout=5`. Errno, time, and whether anything stays queued when the client gives up. | Errno 1205 within the bound → Task 3 maps 1205 to P565. Not bounded → Task 3 relies on `boundedExec`'s client-side bound, which kills the waiting session, and maps that error to P565. |
| U-9 | Verified replication; `ALTER INSTANCE RELOAD TLS` with a new certificate of the same CA; then with an expired one; then `STOP/START REPLICA IO_THREAD`. IO state and errno each time. | Keeps running, fails only on reconnect → Task 10 README sentence "Replikasi yang sedang berjalan tidak terputus." Drops at reload → Task 10 README sentence "Replikasi terputus beberapa detik lalu tersambung lagi sendiri." Record the errno for Task 14's condition table. |
| U-10 | Temporary account on M; copy with CLONE and with a full dump; connect the target; then `DROP USER IF EXISTS` on M. Is the account on the target gone? | Gone → Task 4 as written. Left → Task 4 also makes `mysql.dropUser` for a `dbpanel_klon_…`/`dbpanel_dump_…` account work on a read-only target that is not the master (today it lifts nothing): `sql_log_bin=0` through the lift gate `mysql.createReplUser` uses there; Task 11 sends it to the target right before `mysql.configureReplication`. Each of the two tasks adds a test for it. |
| U-12 | Highest number of donor sessions of the CLONE account during a CLONE of ≥ 200 MB. | Recorded only. |
| U-13 | Binlog Dump whose client stops reading without closing (suspend the test's own client process or a proxy the test runs); `KILL`; how long until the session leaves the process list. | ≤ 10 s → Task 3 `dropWait = 10 * time.Second`. Longer → a shorter wait, `dropWait = 5 * time.Second`; the drop answers `Remaining>0` and stays a debt (Tasks 3 and 9). |
| U-14 | Target with an extra account `x@'%'` and its own `dbpanel_cek`-like account; load a full dump with the agent's `dumpArgs` and flush. Which accounts exist and which passwords log in before and after `FLUSH PRIVILEGES`? | `mysql.user` replaced as a whole → Task 7 cleans only partial copies. Extra accounts survive → Task 7 runs the same cleanup before a full dump too, without re-creating the check login (the dump brings it). |

- [ ] Step: `flock "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/ -run 'TestAccountMeasurements2$' -count=1 -v` (if it exceeds 10 minutes, split it into two top-level tests); append the ledger sections.
- [ ] Step: end the ledger with a table "Ringkasan": U-number, answer in one line, variant the later tasks take. Any answer outside these tables: report BLOCKED instead of finishing.
- [ ] Step: commit `test: account measurements U-4, U-5, U-8..U-10, U-12..U-14`.

### Task 3: Agent — create, drop and list replica accounts on the master

> **Measured (U-5, ruling R313):** a replica whose account was dropped is refused with errno 1045 only when another account on the source still matches its address (in the product: `dbpanel_cek`@'%'); with no matching account the errno is 1130. `TestDropReplicaAccountEndsBinlogDump` keeps a `'%'` account on the source and expects 1045, and has a second case without it that expects 1130. `Remaining` is counted from `performance_schema.threads` as well as the process list (U-13: the process list hides a killed session before its thread ends).

**Files:** Create: `A/replica_account.go`, `A/replica_account_test.go`, `A/replica_account_real_test.go`, `internal/proto/accounts.go`. Modify: `A/driver.go` (register), `A/strict.go`, `A/pins.go` (`refusedByRole`, `masterRefusal`, P101), `A/connections.go` (`serviceAccount` also hides `replicaAccountRe`), the table test files `A/panel_commands_table_test.go`, `A/load_rule_test.go`, `A/pins_test.go`, `A/connections_test.go`; README "Akun yang dibuat panel di master" (P537, P565).

**Interfaces:**
- Consumes: `boundedExec`, `(d *Driver) killSession`, `accountHosts`, `quotePassword`, `d.replUserMu`, `d.allow`, `literalIP`; ledger rows U-5, U-7, U-8, U-11, U-13.
- Produces, in `internal/proto/accounts.go`:

```go
type EnsureReplicaAccountParams struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Password string `json:"password"`
}
type EnsureReplicaAccountResult struct{ Created bool `json:"created"` }
type DropReplicaAccountParams struct{ Name string `json:"name"` }
type DropReplicaAccountResult struct {
	Killed    int `json:"killed"`
	Remaining int `json:"remaining"` // sessions still there when the wait ended
}
type ReplicaAccount struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Sessions int    `json:"sessions"`
	ShapeOK  bool   `json:"shape_ok"`
}
type ReplicaAccountsResult struct{ Accounts []ReplicaAccount `json:"accounts"` }

// Fixed words of agent refusals the panel recognises.
const (
	PhraseAccountDiffers = "sudah ada di master dengan alamat, hak, atau aturan TLS yang berbeda" // P537
	PhraseAccountBlocked = "MySQL menahan perubahan akun"                                          // P565
)
```

and in package mysql: `const replicaAccountGrants = "REPLICATION SLAVE"`, `var replicaAccountRe = regexp.MustCompile(`^dbpanel_r[1-9][0-9]{0,9}_[0-9a-f]{8}$`)`, `func accountIP(host string) (string, error)`: an error text around `proto.UsableAccountIP`. In `internal/proto/accounts.go` also `func UsableAccountIP(host string) (ip string, ok bool)`: the one address rule both sides use (one literal IP, `Unmap()`ed and canonical; not loopback, zero, multicast, link-local with a zone, a name, a pattern or a netmask).

- [ ] Step: write failing table tests in `replica_account_test.go`:
  - `TestReplicaAccountName`: accepted `dbpanel_r12_4fa19c03`, `dbpanel_r1234567890_00000000`; refused `dbpanel_r0_4fa19c03`, `dbpanel_r012_4fa19c03`, `dbpanel_r12_4FA19C03`, `dbpanel_repl`, `dbpanel_dump_4fa19c03`, `dbpanel_r12_4fa19c03x`, `app`.
  - `TestAccountIP` (and the same rows as `TestUsableAccountIP` in `internal/proto`): `10.0.0.5`→`10.0.0.5`, `::ffff:10.0.0.5`→`10.0.0.5`, `2001:DB8::5`→`2001:db8::5`; error for `%`, `10.0.0.%`, `10.0.0._`, `10.0.0.0/255.255.255.0`, `localhost`, `db1`, `127.0.0.1`, `127.9.9.9`, `::1`, `0.0.0.0`, `::`, `224.0.0.1`, `ff02::1`, `fe80::1%eth0`, `""`.
  - `TestReplicaAccountCommandsOnlyOnMaster`: for roles `replica`, `quarantined`, `unassigned` all three commands are refused by `d.allow`/the strict gate; on `master` they pass.
- [ ] Step: write failing real tests in `replica_account_real_test.go`:
  - `TestEnsureReplicaAccountShape`: after ensure on a master, `SHOW CREATE USER` contains `caching_sha2_password` and `REQUIRE SSL`; `SHOW GRANTS` is exactly one line ``GRANT REPLICATION SLAVE ON *.* TO `dbpanel_r12_4fa19c03`@`<ip>` ``; `Created=true`; a second call answers `Created=false` and leaves the binlog position unchanged.
  - `TestEnsureReplicaAccountRefusesOtherShape`: same name at another host; without grants; with `BACKUP_ADMIN` too; with `REQUIRE NONE` → each refused with P537 and `SHOW CREATE USER`/`SHOW GRANTS` unchanged.
  - `TestNoLoneGrantInBinlog`: abort between the two statements (`ensureAccountHook("after-create")` returns an error); the next ensure of that name answers P537; read the binlog events: every `GRANT` for a `dbpanel_r` name is preceded by `CREATE USER IF NOT EXISTS` for the same name.
  - `TestEnsureReplicaAccountUnderBackupLock`: a second session holds `LOCK INSTANCE FOR BACKUP`; the command returns P565 within 20 s and nothing stays queued (`performance_schema.metadata_locks` has no pending row of the agent).
  - `TestDropReplicaAccountEndsBinlogDump`: a replica streams with the account; drop → `Killed>=1`, `Remaining==0`, the account is gone, the replica's reconnect gives errno 1045; dropping again → `0,0` without error.
  - `TestReplicaAccountsLists`: two good accounts, one with an extra privilege, one application account and the dump account → exactly three entries, `ShapeOK` false only for the odd one, `Sessions` counts the live Binlog Dump.
- [ ] Step: run both patterns, expect compile failures.
- [ ] Step: implement. SQL (password through `quotePassword` for the session's `sql_mode`; the account's existence at *any* host is read first under `d.replUserMu`):

```sql
CREATE USER IF NOT EXISTS 'dbpanel_r12_4fa19c03'@'10.0.0.5'
  IDENTIFIED WITH caching_sha2_password BY '<sandi>' REQUIRE SSL;
GRANT REPLICATION SLAVE ON *.* TO 'dbpanel_r12_4fa19c03'@'10.0.0.5';
```

  Drop: `DROP USER IF EXISTS` for every host row of the name, then `KILL` every `information_schema.PROCESSLIST` session of that user, re-read every 250 ms until none is left or `dropWait` ends (10 s, or 5 s; ledger U-13). A session list that cannot be read is an error, never `Remaining=0`. The name must match `replicaAccountRe`; nothing else can be dropped with this command. Strict table: all three `strictRoleRefused`.
- [ ] Step: texts, exact:
  - P537 `akun %s sudah ada di master dengan alamat, hak, atau aturan TLS yang berbeda; agent tidak mengubah akun yang sudah ada dan tidak ada yang diubah`
  - P565 (new, not in the spec; the agent's cause behind P538) `MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan; akun %s belum selesai dibuat atau dihapus`
  - In `A/pins.go`, P101 `masterAccountText` becomes: `server ini dipin sebagai master; perintah %s ditolak untuk akun ini: di master agent hanya membuat akun dbpanel_repl@'%%', akun replikasi per replika (dbpanel_r…), dan akun dump atau salin per pekerjaan dari satu alamat IP, dan hanya menghapus akun per replika, akun dump dan akun salin. Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini.` (Task 16 changes the login's name in it.)
- [ ] Step: run `go test ./internal/proto/ -count=1`; `real ./internal/agent/drivers/mysql/ TestReplicaAccountName TestAccountIP TestReplicaAccountCommandsOnlyOnMaster TestEnsureReplicaAccountShape TestEnsureReplicaAccountRefusesOtherShape TestNoLoneGrantInBinlog TestEnsureReplicaAccountUnderBackupLock TestDropReplicaAccountEndsBinlogDump TestReplicaAccountsLists`; `realall ./internal/agent/drivers/mysql/ '^TestConnections'`; the table tests; the three scan tests; all PASS.
- [ ] Step: commit `feat(agent): per-replica replication accounts on the master`.

### Task 4: Agent — a temporary account for CLONE

**Files:** Modify: `A/users.go`, `A/pins.go`, `A/connections.go`, `internal/proto/mysql.go` (`DumpUserParams`); README "Akun yang dibuat panel di master". Tests that create a dump account today without TLS or at 127.0.0.1 and move to the new rule: `A/users_test.go` (lines ~221-300, 349, 414, 610), `A/pins_test.go` (~265, 335), `A/load_rule_real_test.go` (~439), `A/load_rule_test.go` (`registryParams`), `A/strict_test.go` (`protectedCases`), `A/panel_commands_table_test.go` (~120, 349), `internal/panel/e2e_5b3d_test.go` (~166), `internal/panel/e2e_5b3d_load_test.go` (~125), and the panel sender `P/snapshot.go`.

**Interfaces:**
- Consumes: ledger U-3 (privilege list), U-10, U-12.
- Produces: `proto.DumpUserParams.Purpose string` with JSON tag `purpose,omitempty` (`""` = dump, `"clone"`); package mysql `cloneUserPrefix = managedUserPrefix + "klon_"`, `cloneAccountRe = ^dbpanel_klon_[0-9a-f]{8}$`, `cloneGrants = "BACKUP_ADMIN"`. `mysql.dropUser` and `mysql.sweepDumpUsers` accept both kinds.

- [ ] Step: write failing tests:
  - `TestCloneAccountShape` (real): `Purpose:"clone"`, `User:"dbpanel_klon_4fa19c03"` → `SHOW GRANTS` exactly `GRANT BACKUP_ADMIN ON *.*` (plus `USAGE` line), `REQUIRE SSL`, `PASSWORD EXPIRE INTERVAL 1 DAY`, `max_user_connections = 0`.
  - `TestCloneWithCloneAccount` (real): `CloneFrom` with it succeeds; a `mysqldump` and a replica channel with it are refused.
  - `TestCopyAccountRules` (table, role master): purpose/name mismatch refused; `RequireSSL:false` refused for both purposes; host `%`, name, loopback refused for both (`accountIP`), on every role; unknown purpose refused with `parameter purpose tidak dikenal: %q`.
  - `TestSweepCoversCloneAccounts` (real): a `dbpanel_klon_` account older than the limit and without sessions is dropped, a younger one and one with a session stay; the hourly sweep uses the same 6-hour rule as dump accounts.
- [ ] Step: run them, expect failure; implement. One rule for both purposes; no exception for dump accounts is kept.
- [ ] Step: move the listed tests: rows with `10.0.0.2` get `RequireSSL: true`; tests that log in with the account start their server with `BindHostIP: true`, use `FromHost: testmysql.HostIP(t)`, connect to `HostIP(t):Port` and use TLS. `TestDumpUserLifecycle` no longer proves that TLS is optional; it proves that it is required. The panel always sends `RequireSSL: true` and `SSL: true` for a dump.
- [ ] Step: run `real ./internal/agent/drivers/mysql/ TestCloneAccountShape TestCloneWithCloneAccount TestCopyAccountRules TestSweepCoversCloneAccounts`; `realall ./internal/agent/drivers/mysql/ 'DumpUser|^TestSweepDump|^TestPinned|^TestMasterRefuses|^TestLoadRule'`; the table tests; the scan tests; `go test -short ./internal/panel/... -count=1`; and by name the e2e tests around the two edited lines. PASS.
- [ ] Step: commit `feat(agent): temporary BACKUP_ADMIN account for CLONE`.

A master with TLS switched off cannot be copied from after this task; Siapkan master requires a certificate, so no managed master is in that state.

### Task 5: Agent — `mysql.testSourceLogin`

**Files:** Create: `A/source_login.go`, `A/source_login_test.go`, `A/source_login_real_test.go`. Modify: `internal/proto/accounts.go`, `A/strict.go` (`strictProtected`), `A/driver.go`, `A/peer.go` (the constant of P529), `A/panel_commands_table_test.go`, `A/load_rule_test.go`, `A/strict_test.go`; README (P529).

**Interfaces:**
- Consumes: `proto.PeerCred`, `parseCA`, `peerIdentity`/`peerWire` (`A/peer_identity.go`), `validatePeer`.
- Produces:

```go
type TestSourceLoginParams struct {
	Source       PeerCred `json:"source"` // host, port, check login; SSLCA (a path) and Verify are not read
	CAPEM        string   `json:"ca_pem"`
	TestUser     string   `json:"test_user,omitempty"`
	TestPassword string   `json:"test_password,omitempty"`
}
type TestSourceLoginResult struct {
	LocalAddr  string `json:"local_addr"`  // this end of the connection, one IP
	SeenHost   string `json:"seen_host"`   // host part of USER()
	ServerUUID string `json:"server_uuid"`
	TestOK     bool   `json:"test_ok"`
	TestErrno  int    `json:"test_errno,omitempty"`
	TestError  string `json:"test_error,omitempty"` // cut, never the password
}
```

- [ ] Step: write failing real tests: `TestSourceLoginReportsAddresses` (via `HostIP`: `LocalAddr == SeenHost == HostIP`, `ServerUUID` equals the server's); `TestSourceLoginTestsAccount` (right account → `TestOK`; account bound to `192.0.2.10` → `TestOK=false`, `TestErrno=1045`, command itself succeeds); `TestSourceLoginRefusesWrongCertificate` (certificate of another CA, and right CA but other host name → error; a proxy the test runs sees no login packet after the TLS failure); `TestSourceLoginWithoutLocalMySQL` (driver whose host has no MySQL → still works); `TestSourceLoginNeedsCA` (`CAPEM:""` → refused with P529 before dialing; `Source.Verify:false` or an empty `Source.SSLCA` with a good `CAPEM` → accepted, and the connection is still verified).
- [ ] Step: write unit test `TestSourceLoginOnQuarantinedNeedsApproval`: role quarantined without root's approval → `needs_local_approval`; nothing dialed.
- [ ] Step: text P529, a constant in `A/peer.go` that Task 17 uses for every other command: `perintah %s ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini tidak memintanya; tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi`
- [ ] Step: implement. This command always verifies, whatever the parameters say, because its CA travels in `ca_pem`; an empty `ca_pem` is the only thing it refuses with P529. (The panel's `findSourceView`, Task 9, still sets `Source.Verify = true`, so that no credential leaves the panel without it.) One connection per login, each verified against `CAPEM` and `Source.Host`, 10 s each. The first login failing is the command's error (its text names host:port and the cause, as `peerFail` words it); the second login failing is a result. It writes nothing on this server and does not read or move pins. `mysql.probeSource` is unchanged.
- [ ] Step: run `realall ./internal/agent/drivers/mysql/ '^TestSourceLogin'` and the table tests, PASS. Commit `feat(agent): verified login test against a replication source`.

### Task 6: Agent — change a replica's account in place; repoint with two accounts

**Files:** Create: `A/replication_account.go`, `A/replication_account_test.go`, `A/replication_account_real_test.go`. Modify: `A/repoint.go`, `A/strict.go` (`strictRoleRefused`), `A/pins.go`, `A/driver.go` (register), `A/load_rule_test.go` (list, `registryParams`, `needsChannel`), `A/panel_commands_table_test.go`, `internal/proto/accounts.go`, `internal/proto/mysql.go` (`RepointParams`), README (P558, P566).

**Interfaces:**
- Consumes: `lockLoadOpen`, `lockBeforeLoad`, `heldRefusal`, `refuseForeignChannel`, `checkCA`, `currentStatus`, `d.pins.Source`; ledger U-4.
- Produces: `proto.SetReplicationAccountParams{User, Password, SSLCA string}` (JSON `user`, `password`, `ssl_ca`), answer `proto.ReplicaStatus`; `proto.PhraseNoChannel = "tidak ada pengaturan replikasi di server ini"` (P558) and `proto.PhraseOtherSource = "bukan sumber yang dipin"` (P566) for the panel; `proto.RepointParams.ReplUser`, `.ReplPassword` (JSON `repl_user,omitempty`, `repl_password,omitempty`).

- [ ] Step: write failing tests:
  - `TestSetReplicationAccountKeepsRelayLog` (real): SQL thread held behind with ≥ 100 fetched transactions, master then purges its binlogs. Variant A: run the command, then release the applier. Variant B: start the command on a goroutine, see that no `CHANGE` was sent while the applier is held, release it, wait for the command. Either way the replica then holds every transaction, and the replica's status shows the new user's session on the master and `SSLVerifyServerCert`.
  - `TestSetReplicationAccountRefusals` (fake): no channel → P558; role not `replica` → role refusal; held replica → the existing hold refusal; `SSLCA:""` → refused by `checkCA`; user not matching `replicaAccountRe` → `akun %s bukan akun replikasi per replika`; configured source differs from the pinned source → P566. In every case the fake logs no `STOP`/`CHANGE`/`START`.
  - `TestSetReplicationAccountRestartsIOAfterFailure` (fake): `CHANGE` fails and the IO thread ran before → `START REPLICA IO_THREAD` is sent and the error is returned; a failing restart is part of the error.
  - `TestSetReplicationAccountStatements` (fake): the exact order below, no `SOURCE_HOST`, no `SOURCE_PORT`, password absent from the driver's log.
  - `TestRepointUsesReplicaAccount` (real): `NewMaster.User` = check login, `ReplUser` = a `dbpanel_r…` account → the old source and new master are read with the login, `SHOW REPLICA STATUS` shows `Source_User` = the replica account. With `ReplUser` empty the behaviour is today's (Task 16 makes it required).
- [ ] Step: implement variant A (U-4 "kept"):

```sql
STOP REPLICA IO_THREAD;
CHANGE REPLICATION SOURCE TO SOURCE_USER = '…', SOURCE_PASSWORD = '…',
  SOURCE_SSL = 1, SOURCE_SSL_CA = '…', SOURCE_SSL_VERIFY_SERVER_CERT = 1;
START REPLICA IO_THREAD;
```

  Variant B (U-4 "purged or refused"): `STOP REPLICA IO_THREAD`; wait with the existing GTID wait until `Retrieved_Gtid_Set` is in `gtid_executed`, at most 10 minutes, else start the IO thread again and fail with `relay log belum habis diterapkan; akun tidak diganti`; then `STOP REPLICA; CHANGE …; START REPLICA`. Write only the variant the ledger chose. The command takes the load-rule path of `mysql.startReplica` (`lockLoadOpen` → allow → `refuseForeignChannel` → `lockBeforeLoad`).
- [ ] Step: texts:
  - P558 `tidak ada pengaturan replikasi di server ini, jadi akunnya tidak bisa diganti; tidak ada yang diubah. Dari panel, jalankan Resync ulang`
  - P566 (new, not in the spec) `replikasi di server ini mengikuti %s, bukan sumber yang dipin (%s); akunnya tidak diganti dan tidak ada yang diubah. Dari panel, jalankan Resync ulang`
- [ ] Step: list `replication_account.go:<function>` in `TestChannelCommandsListedOrNeedChannel` as `needs a channel and the replica role`, and add the command to that test's "needs a channel" cases.
- [ ] Step: run `realall ./internal/agent/drivers/mysql/ '^TestSetReplicationAccount|^TestRepoint|^TestChannelCommandsListedOrNeedChannel$'`, the table tests and the scan tests; PASS. Commit `feat(agent): change the replication account without losing the relay log`.

### Task 7: Agent — account cleanup before the first copy of a partial replica

**Files:** Create: `A/copy_accounts.go`, `A/copy_accounts_real_test.go`. Modify: `A/dump.go` (`dumpFrom`), `internal/proto/mysql.go` (`SnapshotParams`), `P/create_replica.go` (send the field), README (P567 below).

**Interfaces:**
- Consumes: the lift hold and `resetBinaryLogs` of `dumpFrom`, `boundedExec`, `replicaAccountRe`, `cloneAccountRe`, `replUserName`; ledger U-1, U-14.
- Produces: `proto.SnapshotParams.CheckPassword string` (`check_password,omitempty`); `func cleanCopyAccounts(ctx context.Context, db *sql.DB, checkPassword string) error`; `func makeCheckLogin(ctx context.Context, conn *sql.Conn, password string) error` (creates `replUserName@'%'` with today's grants and `REQUIRE SSL`; Task 16 empties the grants).

| Copy | Cleanup | Check login and other replicas' accounts afterwards |
|---|---|---|
| CLONE | none; all accounts are replaced | come from the master |
| dump of every database | none, neither before nor after the load; the `mysql` schema replaces all accounts (U-14) | come from the master |
| partial dump, first copy (`gtidMode == "ON"` and databases named) | **before** the load: `DROP USER IF EXISTS` for every `dbpanel_r…`, `dbpanel_klon_…` and the check login, then the check login is created at once with `check_password` | check login made locally; other replicas' accounts absent |
| add databases (`COMMENTED`) | none | unchanged |

- [ ] Step: write failing real tests: `TestPartialFirstCopyCleansAccounts` (target holds `dbpanel_r9_00000001@…`, `dbpanel_klon_00000002@…`, the check login with another password, `app@'%'`; after the load the first two are gone, the check login logs in with the new password only, `app` is untouched, `gtid_executed` equals the dump's set, `super_read_only` is ON); `TestFullCopyDoesNotClean` (accounts equal the master's afterwards, including an account created on the master *before* the dump); `TestAddDatabasesKeepsAccounts`; `TestPartialFirstCopyNeedsCheckPassword` (refused with P567 before `RESET BINARY LOGS`; data and binlogs unchanged); `TestRebuildPartialMarkerStillWritten` (rebuild with a partial dump: after `markNobodyAtRebuildEnd` the marker `dbp-nobody` is on the new check login).
- [ ] Step: implement in `dumpFrom` right after `resetBinaryLogs`, inside the existing write window, on one connection with `sql_log_bin=0`. A failure fails the job before the load starts and names no password. In `P/create_replica.go` `replicaSnapshot` sets `CheckPassword` to the topology password for a partial first copy.
- [ ] Step: text P567 (new, not in the spec) `perintah mysql.dumpFrom ditolak: salinan pertama sebagian database butuh sandi login pemeriksaan (check_password); tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi`.
- [ ] Step: run `real ./internal/agent/drivers/mysql/ TestPartialFirstCopyCleansAccounts TestPartialFirstCopyNeedsCheckPassword TestFullCopyDoesNotClean TestAddDatabasesKeepsAccounts TestRebuildPartialMarkerStillWritten`; `realall ./internal/agent/drivers/mysql/ '^TestDumpFrom'` (existing first copies of named databases now send `CheckPassword`); the scan tests and `go test ./internal/panel/orchestrator/ -run 'TestCreateReplica|TestResync' -count=1`; PASS. Commit `feat(agent): clean service accounts before a partial first copy`.

### Task 8: Panel — account table, debts and agent address

**Files:** Create: `S/migrations/0019_replica_accounts.sql`, `S/replica_accounts.go`, `S/replica_accounts_test.go`. Modify: `S/servers.go`, `S/topologies.go`, `S/migrate_test.go`, `internal/panel/agentapi/ws.go` (+ its test).

**Interfaces (produces):**

```go
const (AccountCreating = "membuat"; AccountActive = "aktif"; AccountDrop = "hapus")

type ReplicaAccount struct {
	ID, TopologyID, ServerID int64
	ServerName, Name, Host   string
	PasswordEnc              []byte // nil once state is "hapus"
	State                    string
	EnsuredOn, DroppedOn     int64
	LastError, AgentIP       string
	CreatedAt, ChangedAt     time.Time
}
func (s *Store) AddReplicaAccount(a ReplicaAccount) (ReplicaAccount, error)              // state "membuat"
func (s *Store) ActivateReplicaAccount(id int64, at time.Time) error                     // membuat -> aktif; no error when aktif
func (s *Store) MarkAccountDrop(id int64, at time.Time) error                            // any -> hapus, password NULL
func (s *Store) DropCreatingAccount(id int64, at time.Time) (bool, error)                // hapus only WHERE state = 'membuat'; false when it is not
func (s *Store) MarkOtherAccountsDrop(serverID, keepID int64, at time.Time) (int, error)
func (s *Store) SetAccountEnsured(id, masterID int64, at time.Time) error
func (s *Store) SetAccountDropped(id, masterID int64, at time.Time) error
func (s *Store) SetAccountError(id int64, msg string) error
func (s *Store) ActiveReplicaAccount(serverID int64) (ReplicaAccount, error)             // newest "aktif"; ErrNotFound
func (s *Store) ReplicaAccounts(topologyID int64) ([]ReplicaAccount, error)
func (s *Store) AccountDebts(topologyID int64) (ensure, drop []ReplicaAccount, err error)
func (s *Store) DetachReplicaRow(serverID int64, releaseDebt string, at time.Time) error // one transaction
func (s *Store) SetReleaseDebt(serverID int64, source string) error                      // "" clears it
func (s *Store) SetAgentIP(serverID int64, ip string) error
func (s *Store) SetServerAddress(serverID int64, address string) error
// Server gains AgentIP, ReleaseDebt string.
```

- [ ] Step: write failing tests: `TestMigration0019` (from version 18 with one topology; table and both columns exist, version 19, old rows keep their values); `TestAccountDebtsFollowCurrentMaster` (one `aktif` row with `ensured_on`=1, one `hapus` row with `dropped_on`=1, master 1 → no debts; after `SwapMaster` to 2 → both are debts); `TestCreatingRowIsNeverADebt`; `TestMarkDropForgetsPassword` (column is NULL); `TestDetachReplicaRowAtomic` (replica row gone, all the server's rows `hapus`, debt written, role `unassigned`; a quarantined server keeps its role; when the row is missing: `ErrNotFound` and nothing changed); `TestDropCreatingAccountNeverTouchesActive` (an `aktif` row stays `aktif` with its password; false); `TestAccountRowSurvivesServerDelete`; `TestAccountNameUnique`.
- [ ] Step: migration, exact:

```sql
CREATE TABLE replica_accounts (
  id            INTEGER PRIMARY KEY,
  topology_id   INTEGER NOT NULL REFERENCES topologies(id) ON DELETE CASCADE,
  server_id     INTEGER NOT NULL,            -- stays after the server is deleted
  server_name   TEXT    NOT NULL,
  name          TEXT    NOT NULL UNIQUE,
  host          TEXT    NOT NULL,            -- one literal IP
  password_enc  BLOB,                        -- NULL once 'hapus'
  state         TEXT    NOT NULL CHECK (state IN ('membuat','aktif','hapus')),
  ensured_on    INTEGER NOT NULL DEFAULT 0,  -- master server that holds it
  dropped_on    INTEGER NOT NULL DEFAULT 0,  -- master server that is clean of it
  last_error    TEXT    NOT NULL DEFAULT '',
  agent_ip      TEXT    NOT NULL DEFAULT '', -- agent address the panel saw when it was made
  created_at    TEXT    NOT NULL,
  changed_at    TEXT    NOT NULL
);
CREATE INDEX replica_accounts_server ON replica_accounts(server_id, state);
ALTER TABLE servers ADD COLUMN agent_ip TEXT NOT NULL DEFAULT '';      -- last agent address
ALTER TABLE servers ADD COLUMN release_debt TEXT NOT NULL DEFAULT '';  -- old source (host:port)
```

- [ ] Step: write `TestAgentIPRecorded` in `internal/panel/agentapi`: an accepted agent connection from `10.0.0.5:4711` stores `10.0.0.5`; from loopback stores `""`; `::ffff:10.0.0.5` stores `10.0.0.5`; a store error is logged and the connection stays. Implement where `ws.go` logs "agent connected".
- [ ] Step: `go test ./internal/panel/store/ ./internal/panel/agentapi/ -count=1`, new tests with `-race`; PASS. Commit `feat(panel): replica account table, debts and agent address`.

### Task 9: Panel — the account service

One place decides addresses, creates, proves, ensures and drops accounts. No caller uses it yet, except the debt payer, which has nothing to pay.

**Files:** Create: `P/accounts.go`, `P/accounts_test.go`, `P/account_texts.go`. Modify: `P/runner.go` (`jobState.AccountID int64`, JSON `account_id,omitempty`; job failure, cancel and resume hooks), `P/promote.go` (`OnOnline`), `internal/panel/listener_impl.go` (daily pass next to `RenewMySQLTLS`), `P/fake_test.go` (fake agents answer the new commands), `H/handlers_audit.go` (labels), README.

**Interfaces:**
- Consumes: Tasks 3, 5, 8; `agentCall`, `oldAgentError`, `peerCred`, `store.AddAuditRecord`, `store.LogAudit`.
- Produces:

```go
type accountReason string
const (
	reasonCreate accountReason = "buat"; reasonResync accountReason = "resync"
	reasonRebuild accountReason = "bangun ulang"; reasonPromote accountReason = "promote"
	reasonRepair accountReason = "perbaikan"
)
type actor struct{ User, JobID string } // User "" = the job; the audit row names one of them

type sourceView struct{ IP, Local, Seen string }

// findSourceView finds the address the master accepts serverID from (P535, P536, P556).
func (r *Runner) findSourceView(ctx context.Context, call agentCall, topo store.Topology, serverID int64) (sourceView, error)
// makeReplicaAccount writes the row, creates the account and proves the login (P534, P538, P556).
// logf receives the job log lines. The row comes back in state "membuat". Until release is called
// the orphan pass leaves it alone: call it after the job stored AccountID, or after activation.
// On an error the row is already "hapus" and release is a no-op.
func (r *Runner) makeReplicaAccount(ctx context.Context, call agentCall, topo store.Topology, serverID int64, v sourceView,
	why accountReason, by actor, logf func(level, format string, args ...any)) (acc store.ReplicaAccount, release func(), err error)
// ensureReplicaAccount makes sure acc exists on topo's current master and logs in from its replica.
func (r *Runner) ensureReplicaAccount(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount) error
func (r *Runner) accountPassword(acc store.ReplicaAccount) (string, error)
// dropReplicaAccount pays one drop debt; paid is false when it stays owed (cause says why).
func (r *Runner) dropReplicaAccount(ctx context.Context, topo store.Topology, acc store.ReplicaAccount) (paid bool, cause error)
func (r *Runner) payAccountDebts(ctx context.Context, topologyID int64)
func (r *Runner) PayDebts(ctx context.Context) // every topology whose master is online; daily
func (r *Runner) auditAccount(action string, serverID int64, detail map[string]any, outcome string, by actor)
// accountError is what the functions above return: Msg is the P text, Short the bare cause for P552.
type accountError struct{ Msg, Short string } // Error() returns Msg
```

- [ ] Step: write failing tests with fake agents:
  - `TestFindSourceViewAddress` (table): seen `10.0.0.5`, local `192.168.1.5` → `10.0.0.5`; seen a name, local `10.0.0.5` → `10.0.0.5`; seen a name, local `127.0.0.1` → P536; seen `127.0.0.1`, local `127.0.0.1` → P536; seen `127.0.0.1`, local `10.0.0.5` → `10.0.0.5` (the login test then decides); seen `::ffff:10.0.0.5` → `10.0.0.5`; other `server_uuid` than the master's last known one → P535 with cause `server MySQL di alamat itu bukan master ini`; unknown command → P556 and `AgentNeedsUpgrade`.
  - `TestAccountRowBeforeCommand`: when `mysql.ensureReplicaAccount` arrives at the fake master, the row already exists in state `membuat` with the same name and host.
  - `TestAccountDiffersUsesNewNameOnce`: first answer P537 → that row is `hapus`, a second name is created, the job log has one line; a second P537 → the job fails with the agent's text.
  - `TestAccountLoginTestFails`: `test_ok=false` → P534 with replica, master, seen, local; the row is `hapus`.
  - `TestAccountBlockedByBackup`: agent answer containing `proto.PhraseAccountBlocked` → P538; row `hapus`.
  - `TestDebtsReviveAfterSwapMaster`: after `SwapMaster`, `payAccountDebts` ensures every `aktif` row and drops every `hapus` row on the new master, then sends nothing on a second pass.
  - `TestDropDebtStaysWhenSessionsRemain`: `Remaining:1` → `dropped_on` unchanged, `last_error` = `1 sambungan akun itu belum terputus`; the next pass sends the drop again.
  - `TestPanelDiedWithCreatingRow`: a `membuat` row whose job was failed by `Resume` becomes `hapus` and is dropped on the next pass; one whose server has a job that is queued, running or waiting is left alone.
  - `TestOrphanPassSkipsAccountInProgress`: no job at all; the fake master blocks `mysql.ensureReplicaAccount`; `payAccountDebts` runs on the same topology meanwhile → no `mysql.dropReplicaAccount`, the row stays `membuat`. After `release` without activation the next pass drops it.
  - `TestSourceCredentialSaysVerify`: the `Source` that `findSourceView` and the login proof send has `Verify: true`, and `ca_pem` is the panel's MySQL CA.
  - `TestFailedOrCanceledJobDropsItsAccount`: a job with `AccountID` whose account is still `membuat` marks it `hapus` on fail and on cancel (through `DropCreatingAccount`); an `aktif` one stays `aktif` and no drop is sent.
  - `TestAccountAudit`: created (replica, master, name, IP, reason), dropped (sessions killed), delayed and later paid (reason), actor user or job; `strings.Contains` finds no password in any audit row, job log line or slog record.
- [ ] Step: implement. Rules the tests do not show:
  - Name: `dbpanel_r<serverID>_` + 8 random lower-case hex digits; password `newReplPassword()`.
  - Address: `Seen` when `proto.UsableAccountIP` accepts it, else `Local` when it is accepted, else P536. The credential is `peerCred`'s with `Verify = true`.
  - In progress: `Runner.accountsMaking map[string]struct{}` (account names) with its own `accountsMu`, in `P/accounts.go`. `makeReplicaAccount` adds the name *before* it writes the row; `release` removes it. The orphan pass is part of `payAccountDebts`: read the `membuat` rows, skip names in the set, skip rows whose `server_id` has an unfinished job, and pass the rest to `DropCreatingAccount`, which changes nothing when the row was activated meanwhile. After a panel restart the set is empty, which is right: whoever was making the account is gone.
  - `accountError.Short` is set for every text below and names no button except **Pasang ulang agent** (P556). Callers without a job (`RepointNow`, reconnect) show it inside P552; a job whose target was already changed shows it inside P572 (Task 11), because the full texts say that nothing was deleted or changed and end with **Ulangi**.
  - `payAccountDebts` runs under a per-topology mutex, skips a master that is offline, and for an `aktif` row only runs `mysql.ensureReplicaAccount` (no login test: the replica may be off).
  - `OnOnline(serverID)`: when the server is a topology's master, pay its debts on a goroutine as the other owed work does. Panel start needs nothing extra: agents reconnect.
  - Audit actions: `replica_account_create`, `replica_account_drop`, `replica_account_drop_delayed`, `replica_account_drop_paid`; labels "Akun replika dibuat", "Akun replika dihapus", "Penghapusan akun replika tertunda", "Penghapusan akun replika selesai". A failed login test goes to the job log, not to audit.
- [ ] Step: texts, exact, in `P/account_texts.go`:
  - P534 `Replika %s belum bisa masuk ke master %s dengan akun barunya. Master melihat replika ini dari alamat %s, sedangkan replika menyambung dari alamat %s. Belum ada data yang dihapus. Bila ada NAT atau proxy di antara keduanya, pastikan replika selalu keluar dari satu alamat yang tetap, lalu tekan Ulangi.`
  - P535 `Server %s tidak bisa menghubungi MySQL master %s di %s. Sebab: %s. Belum ada yang diubah. Periksa jaringan dan firewall ke alamat itu, lalu tekan Ulangi.`
  - P536 `Alamat IP replika %s menurut master tidak bisa dipastikan (master melihat: %s; replika menyambung dari: %s). Belum ada yang diubah. Pastikan replika menyambung ke master lewat alamat IP yang tetap dan bukan lewat 127.0.0.1, lalu tekan Ulangi.`
  - P538 `Akun replikasi belum bisa dibuat di master %s: MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan. Belum ada data yang dihapus. Tunggu cadangan selesai, lalu tekan Ulangi.`
  - P556 `Agent di %s versi lama dan belum mengenal akun per replika. Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi.`
- [ ] Step: `go test ./internal/panel/orchestrator/ -run 'TestFindSourceView|TestAccount|TestDebts|TestDropDebt|TestPanelDied|TestOrphanPass|TestSourceCredential|TestFailedOrCanceledJob' -count=1`, whole package, new tests with `-race`; PASS. Commit `feat(panel): replica account service with debts`.

### Task 10: Panel — Siapkan master installs the certificate or fails

**Files:** Modify: `P/prepare_master.go`, `P/tls.go`, `P/account_texts.go`, `P/gate.go` only if a prerequisite text names the skipped step, `A/preflight.go`, `A/tls.go`, `internal/proto/mysql.go`, `W/server_detail.html`, tests `P/prepare_master_test.go`, `P/tls_test.go`, `A/preflight_test.go`, `A/tls_test.go`; README "Siapkan master" and "Sertifikat MySQL".

**Interfaces:**
- Consumes: `installCert`, `ensureTopology`, `accountExistsOnPinnedMaster`; ledger U-9.
- Produces: `proto.PreflightResult.ClientCertRefusal string` (`client_cert_refusal,omitempty`; the agent's sentence naming the accounts, empty when an install would be accepted); `proto.TLSInstallParams.CheckOnly bool` (`check_only,omitempty`: nothing is written; the answer's `Serial`/`NotAfter` are those MySQL serves now, proved against the agent's installed files); `proto.PhraseOldCertNotBack = "pengembalian ke sertifikat lama juga gagal"` used by `rollbackTLS`; `jobState.TopologyMade bool` (`topology_made,omitempty`); `func (jr *jobRun) mustInstallCert(serverID int64, wrap func(cause error) error) func(context.Context, bool) (outcome, error)`.

- [ ] Step: write failing agent tests: `TestPreflightReportsClientCertAccounts` (real: `ssl_ca` not the panel's and an account `REQUIRE X509` → `ClientCertRefusal` names it; with the panel's CA, or without such an account → empty; an unreadable `mysql.user` → the preflight fails, not empty); `TestTLSInstallCheckOnly` (real: after an install and a restart, `CheckOnly` answers the installed serial and changes no file and no variable; with other files in place → error).
- [ ] Step: write failing panel tests:
  - `TestPrepareMasterStopsBeforeAnyChangeOnClientCertAccounts`: `ClientCertRefusal` set → step 1 fails with the labelled agent words followed by P532; no `mysql.configure` was sent.
  - `TestPrepareMasterCertFailureFailsJob`: `mysql.tlsInstall` error → job `failed` with P530 and the cause, no `mysql.createReplUser` sent; with `PhraseOldCertNotBack` in the cause the third sentence is replaced; an old agent (`unknown command`) fails the job too, nothing is skipped.
  - `TestPrepareMasterCreatesLoginLast`: command order `configure`, `tlsRequest`, `tlsInstall`, `restart` (when needed), `tlsInstall{check_only}`, `createReplUser`; the serial of the check differing from `server_tls` → job fails and no login is created.
  - `TestPrepareMasterRetryEveryStep`: fail the job in each step before the login is created; **Ulangi** ends in success with one topology and the same login password.
  - `TestPrepareMasterLostLoginAnswer`: the login was created but the answer was lost; **Ulangi** stops with today's `DROP USER` text, as it does now. (Task 16 replaces this ending with success.)
- [ ] Step: implement. The five step names and their order are unchanged; `ensureTopology` stays in step 2 (the certificate must hold the topology's source address), only the login moves to **Verifikasi**. In step 3 a client-certificate refusal of the installer is worded like P532. `installCertOrSkip` stays only for Task 11's remaining use.
- [ ] Step: in `W/server_detail.html` the certificate button always reads **Pasang sertifikat MySQL** (today it reads "Perbarui sertifikat MySQL" once a certificate exists, which P533, P551 and P557 would name wrongly); change `checkMasterCertHost`'s text and README/Panduan mentions to that label.
- [ ] Step: texts, exact:
  - P530 `Sertifikat MySQL tidak bisa dipasang di master %s, jadi master belum siap dipakai untuk replikasi. Sebab: %s. Data dan sertifikat lama tidak berubah. Perbaiki sebabnya, lalu tekan Ulangi.` Third sentence when the rollback failed too: `Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu.`
  - P532 `Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut. Ubah dulu akun itu supaya tidak memakai sertifikat klien (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya siap, lalu tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien, server ini tidak bisa dipakai sebagai master atau replika di panel.`
- [ ] Step: README: "Siapkan master" says the certificate is part of the job and that the job fails without it; "Sertifikat MySQL" says client-certificate accounts stop the job (P532) and what an expired certificate does, with the U-9 sentence from the ledger.
- [ ] Step: run `realall ./internal/agent/drivers/mysql/ '^TestPreflight|^TestTLSInstall'`; `go test -short ./internal/panel/... -count=1`; `realall ./internal/panel/ '^TestE2ECreateReplica'`; PASS. Commit `feat: Siapkan master requires the MySQL certificate`.

### Task 11: Panel — Buat replika, Resync ulang, rebuild and add databases

**Files:** Modify: `P/create_replica.go`, `P/resync.go`, `P/snapshot.go`, `P/change_databases.go`, `P/tls.go` (remove `installCertOrSkip`), `P/runner.go` (stored jobs, `connectIndex`), `P/account_texts.go`, tests `P/create_replica_test.go`, `P/resync_test.go`, `P/snapshot_test.go`, `P/change_databases_test.go`, `P/rebuild_test.go`; README "Buat replika".

**Interfaces:**
- Consumes: `findSourceView`, `makeReplicaAccount`, `ensureReplicaAccount`, `accountPassword`, `payAccountDebts`, `MarkOtherAccountsDrop`, `ActivateReplicaAccount`, `mustInstallCert`, `proto.DumpUserParams.Purpose`.
- Produces: `stepAccountName = "Buat akun replikasi"`; `jobState.AccountIP string` (`account_ip,omitempty`), beside `AccountID` from Task 9; steps `Periksa master, Periksa server tujuan, Buat akun replikasi, Pasang MySQL, Siapkan replika, Salin data, Pasang sertifikat MySQL, Sambungkan replikasi, Verifikasi` (Resync ulang without `Pasang MySQL`; `installStep` becomes 3).

- [ ] Step: write failing tests:
  - `TestCreateReplicaStepNames`: exactly the list above, and the resync list.
  - `TestCreateReplicaLoginTestFailsBeforeAnythingDestroyed`: `test_ok=false`, seen `203.0.113.7`, local `10.0.0.5` → the job fails in **Buat akun replikasi** with P534 naming both; the target received no `mysql.install`, `configure`, `resetReplica`, `dropDatabases`, `cloneFrom`, `dumpFrom`; the account is `hapus` and dropped. Run it for create, resync (the old replication was never stopped, the old account is still `aktif`) and rebuild.
  - `TestCreateReplicaNeedsMasterCert`: no `server_tls` row → P559 in step 1; a store error → that error, never P559.
  - `TestCreateReplicaOldTargetAgent`: `mysql.testSourceLogin` unknown → P556, nothing destroyed.
  - `TestCopyAccountsUseProvenAddress`: with CLONE, `createDumpUser{purpose:"clone", user:"dbpanel_klon_…", from_host: AccountIP}` and the same user in `cloneFrom`; with a dump `dbpanel_dump_…`; both dropped afterwards and on failure and cancel.
  - `TestCopyAndReplicationAlwaysVerified`: every `cloneFrom`, `dumpFrom`, `configureReplication` in every path (create, resync, rebuild, add databases) carries `ssl_ca` and verify true.
  - `TestReplicaCertFailureFailsJob`: P531, no `configureReplication`; **Ulangi** from that step does not copy again.
  - `TestConnectEnsuresAccountFirst`: `ensureReplicaAccount` precedes `configureReplication`; the row is `aktif` before `configureReplication` leaves; user and password are the replica's, not the topology's.
  - `TestVerifyUnprovenLinkStopsReplication`: IO not verified within 1 minute → `mysql.stopReplica` sent, P533, the previous account still `aktif`; proven → other accounts of that server become `hapus` and are dropped.
  - `TestRetryMakesAccountAgain`: job failed after the copy, its account dropped; **Ulangi** at **Sambungkan replikasi** makes a new account (new name) and succeeds.
  - `TestAccountFailureAfterCopyClaimsNothing`: the retry at **Sambungkan replikasi** cannot make or prove the account (each of the causes of P534, P535, P536, P538, P556) → P572 with the short cause; the message contains neither `Belum ada` nor `tidak ada yang diubah`.
  - `TestAddDatabasesNeedsMasterCert`: P571 before `mysql.dropDatabases` or any other change on the replica; the same for an address that cannot be found (P535/P536). On a retry after databases were already dropped, the address causes appear inside P572.
  - `TestStoredJobWithoutAccountStep`: a waiting job stored by an earlier panel (8 steps) is failed on Ulangi/Setujui with the existing "pekerjaan punya %d tahap" error, never run without the account step.
- [ ] Step: implement.
  - The approval to delete data stays where it is today, in **Periksa server tujuan** (or **Pasang MySQL** when MySQL is missing); what the account step guards is every command that changes the target. In a rebuild, root's local approval is therefore given before `mysql.testSourceLogin` is sent to the quarantined server.
  - `replicaAccountStep`: `findSourceView` → `makeReplicaAccount` with reason `buat`, `resync` or `bangun ulang`; stores `AccountID` and `AccountIP`, then calls `release`. A helper `jr.currentAccount(ctx)` used by later steps returns the job's account when it is `membuat`/`aktif`, else makes a new one from `findSourceView`.
  - No account host comes from `dumpAccountHost` any more; keep it and `lookupIP` only for `P/promote_sentbox.go`, which compares addresses with it. Remove every branch on `MasterTLS`/`TLSVerify` false; add databases checks the master's certificate (P571) and runs `findSourceView` for its dump account at the top of its copy step, before `dropAddExisting`. In the panel's own job path `verifySnapshot` always runs.
  - **Verifikasi** waits with `awaitVerifiedLink` (1 minute) before `waitCaughtUp`. `awaitVerifiedLink` no longer only warns.
  - A failed or canceled job whose account is `aktif` keeps it (the replica may be using it); one still `membuat` drops it (Task 9).
- [ ] Step: texts, exact:
  - P531 `Sertifikat MySQL tidak bisa dipasang di replika %s. Replikasi belum disambungkan. Sebab: %s. Perbaiki sebabnya, lalu tekan Ulangi; data yang sudah tersalin tidak disalin ulang.` (a client-certificate cause is followed by P532)
  - P533 `Replikasi di %s dihentikan: sambungan ke master %s belum terbukti memakai sertifikat yang benar dalam 1 menit. Pesan MySQL: %s. Pastikan jam kedua server benar, lalu buka halaman server %s dan jalankan Pasang sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi.`
  - P559 `Master %s belum punya sertifikat MySQL dari panel, jadi replika tidak bisa dibuat. Belum ada data yang diubah. Buka halaman server %s, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi.`
  - P571 (new, not in the spec; add databases) `Master %s belum punya sertifikat MySQL dari panel, jadi database tidak bisa ditambahkan ke replika %s. Belum ada data yang diubah. Buka halaman server %s, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi.`
  - P572 (new, not in the spec; an account or address failure once the job has changed the target) `Pekerjaan di %s berhenti karena akun replikasi atau alamatnya belum bisa dipakai di master %s. Sebab: %s. Perbaiki sebabnya, lalu tekan Ulangi.`
- [ ] Step: README "Buat replika": add the step **Buat akun replikasi** (what it proves, P534) and delete the paragraph "Bila master belum punya sertifikat"; Panduan where it lists the steps.
- [ ] Step: `go test -short ./internal/panel/... -count=1`; new tests with `-race`; `realall ./internal/panel/ '^TestE2ECreateReplica|^TestE2ESelective|^TestE2EAddDatabase'`; PASS. Commit `feat(panel): replicas get their own proven account before any data is touched`.

### Task 12: Panel — promote and repoint with per-replica accounts

> **Measured (U-5, ruling R313):** wherever this task says errno 1045, errno 1130 counts the same (the source has no account matching the replica's address). `TestReplicaWith1045IsNotAHealthyCandidate` gets a table case for 1130, and P568 prints the errno that was reported instead of a fixed 1045.

**Files:** Create: `P/replica_address.go`, `P/replica_address_test.go`. Modify: `H/handlers_audit.go` (label), `P/promote.go`, `P/promote_view.go`, `P/quarantine_retry.go`, `P/held.go`, `P/request_waits.go`, `H/router.go` (wait table), `W/promote.html`, `P/account_texts.go`, tests `P/promote_test.go`, `P/repoint` tests, `P/promote_view_test.go`; README and Panduan promote sections (P552, P557, P568).

**Interfaces:**
- Consumes: Task 6 (`ReplUser`, `ReplPassword`, `mysql.setReplicationAccount`), Task 9, `mustInstallCert`, `awaitVerifiedLink`.
- Produces: `func (r *Runner) prepareReplicaLink(ctx context.Context, call agentCall, topo store.Topology, rep store.Replica, why accountReason, by actor) (store.ReplicaAccount, error)` (address, account on the current master, login proof; a new account, already **`aktif`**, when the address differs or none is recorded); `Candidate.LinkErrno int`; `func (r *Runner) installReplicaCert(ctx context.Context, serverID int64) error` (certificate outside a job, same three TLS commands); `func (r *Runner) followReplicaAddress(ctx context.Context, serverID int64, oldIP, newIP string, by actor, logf func(level, format string, args ...any)) error`, the one place that follows an address change (Task 14 uses it too).

**Rule:** before a replica is pointed at a master, its account exists there, the login test succeeded, and its row is `aktif`. Nothing about accounts runs before the new master is opened.

- [ ] Step: write failing tests:
  - `TestPromoteOpensBeforeAnyAccountWork`: in planned and emergency promotes no `ensureReplicaAccount`, `dropReplicaAccount` or `testSourceLogin` leaves before `mysql.promote` succeeded; a master that refuses every account command still ends promoted, with the other replicas in `needs_repoint`.
  - `TestRepointOrderPerReplica`: after `SwapMaster`, per replica: `testSourceLogin` → `ensureReplicaAccount` (same name, same password) → `testSourceLogin` with the account → `mysql.repoint` with `new_master.user` = topology login and `repl_user` = replica account → verified link. One replica failing does not stop the next.
  - `TestRepointCreatesMissingAccountsOnPartialMaster`: the new master answers `created=true` for two replicas; both end `ready` without an operator step.
  - `TestRepointAfterAddressChangeMakesNewAccountOnNewMaster`: account host `10.0.0.5`, the new master sees `10.0.0.9` → a new account at `10.0.0.9` is made on the **new** master, `followReplicaAddress` ran before the new account was made, the old account becomes `hapus` after the verified link. Run it through the promote step, `RepointNow` and `OnOnline`.
  - `TestNewAccountActiveBeforeRepoint`: when `mysql.repoint` (or `mysql.setReplicationAccount`) with a new account reaches the fake replica, that account's row is `aktif`. Then let the command take effect but its answer be lost, fail or cancel the promote job, restart the panel and run `payAccountDebts`: no `mysql.dropReplicaAccount` for that name is ever sent, and the next attempt uses the same account.
  - `TestFollowReplicaAddress` (table): `servers.address` = old IP → set to the new IP, certificate re-issued and naming it, audit `server_address_change` with old and new; address a DNS name or another IP → unchanged, no certificate command, P557; the certificate install fails → the old address is put back, the error is returned, no new account is made, and the next attempt does everything again; store error → error, nothing sent.
  - `TestRepointAnswerLost`: `mysql.repoint` took effect but its answer was lost; the next attempt finds the replica's reported source and pin equal to the topology's source and finishes with `mysql.setReplicationAccount` instead of failing on "sudah dipin". When the agent refuses that with `proto.PhraseNoChannel` or `proto.PhraseOtherSource` (both texts name **Resync ulang**, which `needs_repoint` does not offer), the replica's state becomes `failed` with the agent's words, and the page offers **Resync ulang**; test that too.
  - `TestPromoteDropsCandidateAccountAndOldDebts`: the candidate's account becomes `hapus`; every `hapus` row of the topology is dropped on the new master; nothing is ever sent to the quarantined old master.
  - `TestReplicaWith1045IsNotAHealthyCandidate`: live report with errno 1045 and IO not `Yes`, state `ready`/`attention`, not held, following the topology's source, no unfinished job, and no existing reason against it → a planned promote refuses that candidate with P568 before the lock; an emergency promote shows P568 as a warning and does not refuse.
  - `TestPeerCredFailsClosed`: target without `server_tls` or a store error → an error, no credential. For `sendQuarantine` the quarantine stays pending and is retried, and the page's existing "karantina tertunda" text shows the cause.
  - `TestRepointOldAgent`: P552 with the short cause `agent di replika itu versi lama; klik Pasang ulang agent di halaman server itu`; state `needs_repoint`.
- [ ] Step: implement. `repointReplica` gets `prepareReplicaLink` in front; its outcome `needs_repoint` carries P552 with `accountError.Short`. A new account is activated inside `prepareReplicaLink`, after the login proof and before it returns, and only then `release` is called. `prepareReplicaLink` calls `followReplicaAddress` before it makes the new account; the other way round, a failed certificate would leave an account that already has the new address, and the next attempt would see no change. `followReplicaAddress` sets the address first (the certificate's names come from it) and restores it on failure; its log lines go to the job log, or, without a job, to `notePanelControlWarning`. After a verified link: `MarkOtherAccountsDrop`, `payAccountDebts`. `WaitRepoint` grows by the new calls (two login tests, one ensure, three TLS commands, one minute of waiting); the wait table in `H/router.go` follows it. `held.go`'s `sourceAccount` keeps the topology login (it only reads).
- [ ] Step: texts:
  - P552 `Replika %s belum mengikuti master baru %s: akun replikasinya belum bisa dipakai (%s). Master baru sudah berjalan. Buka halaman replika itu dan tekan Arahkan sekarang.`
  - P557 `Alamat %s yang tercatat di panel untuk server %s tidak diubah karena berupa nama atau berbeda dari alamat yang dilihat master. Pastikan alamat itu masih menuju server ini; bila tidak, klik Pasang ulang agent supaya panel membaca alamatnya lagi, lalu jalankan Pasang sertifikat MySQL di halaman server itu.`
  - P568 (new, not in the spec) `Master menolak akun replikasi replika ini (error 1045), jadi ia tidak lagi menerima perubahan. Buka halaman replika ini dan tekan Perbaiki sambungan replikasi sebelum promote terencana.` (The button arrives in Task 14, same release.)
- [ ] Step: `go test -short ./internal/panel/... -count=1`, new tests with `-race`; `real ./internal/panel/ TestE2EPromotePlanned TestE2EPromoteEmergency`; PASS. Commit `feat(panel): promote and repoint give every replica its account on the new master`.

### Task 13: Panel — Lepas replika, Hapus and the release debt

**Files:** Create: `P/release_debt.go`, `P/release_debt_test.go`. Modify: `P/controls.go`, `P/prepare_master.go` and `P/create_replica.go` (pay the debt first; `textP393Panel`), `P/request_waits.go`, `internal/panel/listener_impl.go` (health reports, daily pass), `H/handlers_controls.go`, `H/handlers_held.go`, `H/handlers_mysql.go` (`DetachReplica` signature), `H/handlers_servers.go`, `W/replica_detail.html`, `W/server_detail.html`, tests in `P/controls_test.go` and, because they post or read the field `mode`, `H/web_controls_test.go`, `H/web_audit_test.go`, `H/web_confirm_test.go`, `H/web_failed_rebuild_test.go`, `H/guide_readme_test.go`, `internal/panel/e2e_5b3b_test.go`, `e2e_5b3d_test.go`, `e2e_5b3d_honest_test.go`, `e2e_5b3d_note_test.go`, `e2e_browser_csp_test.go`, `e2e_held_test.go`, `e2e_replaccount_test.go`; README "Kontrol replika", "Memakai bekas replika sebagai server mandiri"; Panduan section `bekas-replika-mandiri`.

**Interfaces:**
- Consumes: `DetachReplicaRow`, `dropReplicaAccount`, `payAccountDebts`, `SetReleaseDebt`, `proto.HealthSnapshot{MySQLOK, MySQLRefused, RolePin, SourcePin, Replica}`.
- Produces:

```go
type DetachResult struct{ Notice string } // P545 or P547; "" when everything finished
func (r *Runner) DetachReplica(ctx context.Context, serverID int64) (DetachResult, error)
func (r *Runner) PayReleaseDebt(ctx context.Context, serverID int64) error // background: skips a server with an unfinished job
func (r *Runner) payReleaseDebt(ctx context.Context, serverID int64) error // the work itself; jobs call this. nil: paid, closed or none
func (r *Runner) OnHealth(serverID int64, h proto.HealthSnapshot)         // starts PayReleaseDebt on a goroutine when owed and h.MySQLOK
```

- [ ] Step: write failing tests:
  - `TestDetachReachable`: `stopReplica`, `resetReplica`, `releaseRole` on the replica, then one store transaction, then `dropReplicaAccount` on the master; notice empty. An error of any of the first three cancels the detach and keeps the row.
  - `TestDetachReplicaDead` (table): agent offline; agent answers but its live report has `MySQLOK=false, MySQLRefused=false` and `mysql.status` fails → detach succeeds, `release_debt` = `host:port` of the topology source, P547 first form. `MySQLRefused=true` or a login error → the detach is refused with the agent's error (its exit is the existing Hubungkan MySQL).
  - `TestDetachMasterDead`: P545, row `hapus`, `dropped_on` 0; the master connecting pays it.
  - `TestDetachBothDead`: P547 second form (not P545). Two endings, each its own subtest: the master connects again → the drop is sent to it and the debt cleared; or another replica is promoted first → the *new* master receives the drop.
  - `TestReleaseDebtPaid` (table): pin `replica`, `SourcePin` = debt, following that source → `stopReplica, resetReplica, releaseRole`; following nobody → only `releaseRole`; the debt is cleared only after the last command succeeded.
  - `TestReleaseDebtNeverTouchesAnotherRole` (table): pin `master`, `unassigned`, `quarantined`; pin `replica` with another source; following another source → nothing is sent, the debt is closed and audited with the reason. `PinError != ""` or no report yet → nothing sent, debt kept.
  - `TestJobsPayReleaseDebtFirst`: the running job of Buat replika and of Siapkan master pays the debt of its own server (which does have an unfinished job: this one) and goes on; failure → P562 and nothing else is sent. `TestBackgroundPayerSkipsBusyServer`: `PayReleaseDebt` sends nothing while any job on that server is unfinished, and pays after it ended.
  - `TestDetachCheckLoginOnPartialReplica` (table): replica reachable → the login step runs before the role is released; replica unreachable → the step is skipped, no warning about the login is shown, only P547; step refused or failed → the existing warning, and P490 when the server may be writable.
  - `TestDeleteServerWithDebt`: allowed; no agent command succeeds; the confirmation shows P563; master topology rows are untouched.
  - `TestDeleteMasterDropsAccounts`: agent online → `dropReplicaAccount` for every not-yet-dropped row before the delete; offline → the dialog shows P548 with `DROP USER IF EXISTS 'name'@'ip', …;` for those rows; no rows → no P548.
  - Web: `TestDetachDialogOneOption` (P544 in the dialog, no `name="mode"`, no "biarkan replikasi berjalan"); a POST that still carries a `mode` field comes from a page of the old panel whose operator may have chosen "keep": it is refused with P569 and changes nothing (`msgDetachMode` goes); notices P545/P547 are shown through the existing control-warning flash.
- [ ] Step: implement. `detachReplAccount` stays for partial replicas that are reachable and is skipped without a word when step 1 found the replica unreachable (the login must exist on a detached server, because the master's agent keeps reading it until `forget-replica`), its "Connected" text and branch go. The check login is never dropped from the detached server. Removing the row happens under `startMu` with the refusals checked again, as today. Release debts are retried on connect, on the first report with `MySQLOK`, and daily, always through `PayReleaseDebt`; both functions hold `lockTarget(serverID)` while they send. Old end-to-end and web tests drop the `mode` field; the subtests for "keep" go, and a test that needs replication running after a detach starts it itself as MySQL root, keeping its assertion. `textP393Panel` becomes `Atau dari panel: Lepas replika, lalu jalankan perintah root di atas.` Audit: `release_debt_recorded`, `release_debt_paid`, `release_debt_closed` (old source, reason), labels "Pelepasan replika tertunda", "Pelepasan replika diselesaikan", "Pelepasan replika ditutup tanpa dikirim".
- [ ] Step: texts, exact:
  - P544 `Replikasi di %s dihentikan, dan akun replikasinya di master %s dihapus. MySQL di server ini tetap baca-saja dan datanya tidak dihapus. Untuk mengikuti master lagi, server ini harus dibuat ulang dengan Buat replika.`
  - P545 `Replika %s sudah dilepas, tetapi akunnya di master %s belum terhapus. Panel menghapusnya sendiri begitu agent master tersambung.`
  - P547, account already gone: `MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master sudah dihapus, sehingga server itu tidak bisa mengikuti master lagi. Panel menyelesaikan sisanya begitu server itu tersambung.` Account not gone (replaces P545): `MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master %s juga belum terhapus, jadi server itu masih bisa mengikuti master bila keduanya menyala lagi. Panel menghapus akun itu begitu agent master tersambung, dan menyelesaikan sisanya begitu server itu tersambung.`
  - P548 `Akun replikasi buatan panel di server ini tidak bisa dihapus karena agentnya tidak tersambung. Bila MySQL di server ini masih akan dipakai, jalankan sebagai root MySQL: %s`
  - P561 (server page while the debt stands) `Server ini sudah dilepas sebagai replika, tetapi pengaturan replikasi di dalamnya belum dihapus karena MySQL-nya tidak terjangkau. Panel menyelesaikannya sendiri begitu agent dan MySQL di server ini menyala. Server ini tetap baca-saja.`
  - P562 `Server %s belum selesai dilepas dari peran replikanya (%s). Belum ada yang diubah. Pastikan agent dan MySQL di server itu menyala, lalu ulangi langkah ini. Bila MySQL lama di server itu sudah tidak ada, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu ulangi.`
  - P563 `Server ini tidak terjangkau, jadi peran replika dan pengaturan replikasi di dalamnya tidak bisa dihapus oleh panel. Bila server ini menyala lagi, MySQL-nya tetap baca-saja. Untuk memakainya lagi di panel, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu tambahkan servernya lagi. Untuk memakainya sebagai server mandiri, jalankan dulu sebagai root MySQL di server itu: STOP REPLICA; RESET REPLICA ALL; lalu ikuti Panduan "Memakai bekas replika sebagai server mandiri".`
  - P569 (new, not in the spec) `Halaman ini masih dari versi panel yang lama. Belum ada yang diubah. Muat ulang halaman, lalu tekan Lepas replika lagi.`
- [ ] Step: README/Panduan: one detach option; "Memakai bekas replika sebagai server mandiri" drops the condition about the chosen option and gains the step `STOP REPLICA; RESET REPLICA ALL;` for a server deleted while dead.
- [ ] Step: `grep -rn '"mode": {"\(keep\|stop\)"}' internal/panel --include=*_test.go` finds only the P569 test. `go test -short ./internal/panel/... -count=1`; new tests with `-race`; then every end-to-end test whose function you edited, by name with `real ./internal/panel/ …`; PASS. Commit `feat(panel): detaching a replica removes its account, also when servers are dead`.

### Task 14: Panel — the button Perbaiki sambungan replikasi

> **Ruling R321 (after Task 6):** the agent refuses `mysql.setReplicationAccount` while the applier is stopped with unapplied relay transactions (P584), because `CHANGE` with both threads stopped discards the relay log. So in this task: for a replica `paused` by the panel whose SQL thread is not running, the job sends `mysql.startReplica` BEFORE `mysql.setReplicationAccount` (step 4), not after, and clears `paused` as before; `TestRepairLinkSQLStopped` asserts that order. For an SQL thread stopped by an error the job does not reach the account change: it ends with the applier's error as the agent reports it and P584's guidance; P564 is kept only for the case where the applier stops on an error after the account was changed. `mysql.setReplicationAccount` answering OK does not prove the login: the job checks the receiver status (and the verified link) after it. The agent's texts P585 and P586 name **Start replika** as the exit.

> **Measured (U-5, ruling R313):** in the condition table and the advice, errno 1130 is handled exactly like errno 1045; add the 1130 rows to the table test.

**Files:** Create: `P/repair_link.go`, `P/repair_link_test.go`. Modify: `P/runner.go` (kind, steps, Ulangi), `P/account_texts.go`, `H/router.go`, `H/handlers_controls.go`, `H/handlers_mysql.go` (`replicaPage`), `H/handlers_jobs.go`, `H/handlers_audit.go`, `W/replica_detail.html`, `internal/panel/monitor/explain.go` (advice for 1045), web tests; README "Kontrol replika"; Panduan new section "Alamat replika berubah" (`id="alamat-replika-berubah"`: symptom, button, what happens).

**Interfaces:**
- Consumes: Tasks 6, 9, 12 (`followReplicaAddress`), `ActivateReplicaAccount`, `awaitVerifiedLink`, `HeldView`.
- Produces: `KindRepairLink = "repair_link"`; `func (r *Runner) StartRepairLink(ctx context.Context, replicaServerID int64, user string) (jobID string, err error)`; `func (r *Runner) RepairOffer(rep store.Replica) (RepairOffer, error)` with `type RepairOffer struct{ State RepairState; Text string; OldAccountKnown bool }` and `type RepairState int` with `RepairOffered`, `RepairNotNeeded`, `RepairOtherState` (row not `ready`/`attention`, or quarantined), `RepairBusy` (unfinished job), `RepairHeld`, `RepairOtherSource` (a live report with MySQL up shows no channel, or another source than the topology's), judged in the order `RepairOtherState`, `RepairBusy`, `RepairHeld`, `RepairOtherSource`, then the causes. Without a live report only the panel's own records are judged. The button shows only for `RepairOffered`; route `POST /replicas/{id}/repair-link`; steps `Periksa sambungan`, `Pasang sertifikat MySQL`, `Buat akun replikasi`, `Ganti akun di replika`, `Verifikasi`.

- [ ] Step: write failing `TestRepairOffer` (table), replica state `ready` or `attention` unless said:

| Live state | Offered | Text |
|---|---|---|
| errno 1045, IO not `Yes`; row `agent_ip` = row `host` = 10.0.0.5, `servers.agent_ip` = 10.0.0.9 | yes | P539 with 10.0.0.5 → 10.0.0.9 |
| the same, `servers.agent_ip` empty, equal, or the row's `agent_ip` ≠ `host` | yes | P540 |
| `SSLVerifyServerCert=false`, or `ReplicaUnverified(rep)` (what the gate row judges) | yes | no banner; the button only |
| no `aktif` row, replication running | yes | no banner; dialog with the "tidak tercatat" words |
| stopped by the operator, none of the causes | no | |
| stopped by the operator, one of the causes | yes | as above |
| quarantined, `needs_repoint`, `needs_rebuild`, `failed` | no (`RepairOtherState`) | |
| unfinished job, whatever else holds | no (`RepairBusy`) | |
| held | no (`RepairHeld`) | |
| reported source ≠ topology source, or no channel | no (`RepairOtherSource`) | |
| errno 2003, 1236, 2026 only | no | |

- [ ] Step: write failing job tests:
  - `TestRepairLinkHappyPath`: order `testSourceLogin`, (certificate only when the address changed), `mysql.ensureReplicaAccount`, `testSourceLogin` with the account, `setReplicationAccount`, verified link, then the old account `hapus` and dropped; no `configureReplication`, no copy command, no `dropDatabases`. Ends with P542.
  - `TestNewAccountActiveBeforeRepair`: the row is `aktif` when `mysql.setReplicationAccount` reaches the fake; the command takes effect but its answer is lost; the job is failed, and in a second run canceled: no drop for the new or the old account is sent, also not by `payAccountDebts` after a panel restart.
  - `TestRepairLinkFailureTexts`: certificate install fails → P573; link not verified in 1 minute → P574, replication not stopped; an account or address failure → the texts of Task 9 (this job never deletes data).
  - `TestP568OnlyWithRepairButton`: for every row of the `TestRepairOffer` table, the promote view shows P568 only when `RepairOffer` says `RepairOffered`.
  - `TestRepairLinkUpdatesAddress`: `followReplicaAddress` is called once with the old and the new IP, before the account is made (its cases are Task 12's). `ServerName`-less peers read the replica by the new address afterwards.
  - `TestRepairLinkMasterOffline`: P543 before anything changes. Master MySQL unreachable from the replica: P535.
  - `TestRepairLinkInterrupted`: stop after each step, **Ulangi** ends with one `aktif` row; both accounts stay valid until the link is proven; failure after step 4 keeps both and says so in the log.
  - `TestRepairLinkUnknownOldAccount`: no row → the old account is not touched and the dialog says so.
  - `TestRepairLinkSQLStopped`: `paused` set by the panel and the SQL thread not running → `mysql.startReplica` is sent after step 4 and `paused` cleared; SQL thread stopped by an error → the job ends with P564 instead of P542.
  - `TestRepairLinkLogsForgetReplica`: address changed → P555 with the old address twice.
  - Web: `TestRepairButtonNoPassword` (POST with CSRF only; no confirm token, no password field; the dialog shows P541 and **Ya, perbaiki**; a viewer role cannot post); `TestRepairAudit` (`repair_link_start|done|failed`, `server_address_change` comes from Task 12).
- [ ] Step: implement. The agent compares the channel with its pin (P566); the panel compares the live report's source and `SourcePin` with the topology's source in `Periksa sambungan`. When they differ, or when `RepairOffer` does not say `RepairOffered` at the POST, `StartRepairLink` refuses with P570 and creates no job. The account step stores `AccountID` and calls `release`; step 4 activates the row right before it sends `mysql.setReplicationAccount`. On **Ulangi** the job's account is used again after its login proof when it is `aktif`; otherwise a new one is made. The job's own steps never ask `RepairOffer`: this very job would make it answer `RepairBusy`. A binlog already purged ends in errno 1236, whose existing text names **Resync ulang**; do not add one.
- [ ] Step: texts, exact:
  - P539 `Replikasi berhenti karena alamat %s berubah dari %s ke %s. Master hanya menerima replika ini dari alamat lamanya. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.`
  - P540 `Replikasi berhenti karena master %s menolak akun replika ini. Penyebab yang paling umum adalah alamat IP replika berubah. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.`
  - P541 `Panel akan membuat akun replikasi baru untuk %s di master %s, memasangnya di replika, lalu menghapus akun lamanya. Data tidak dihapus dan aplikasi di master tidak terganggu.` Button `Ya, perbaiki`. When the old account is not recorded, `lalu menghapus akun lamanya` is replaced by `akun lamanya tetap ada di master dan disebut di halaman master`.
  - P542 `Sambungan replikasi %s sudah diperbaiki. Replika mengejar perubahan yang tertinggal.`
  - P543 `Sambungan replikasi %s belum bisa diperbaiki karena agent master %s tidak tersambung ke panel. Belum ada yang diubah. Nyalakan kembali agent atau server master, lalu tekan Perbaiki sambungan replikasi lagi. Bila master itu tidak bisa dipulihkan, gunakan Promote.`
  - P555 `Alamat lama %s masih ada di daftar replika agent master. Ini tidak mengganggu selama alamat itu tidak dipakai server MySQL lain. Bila nanti dipakai server lain dan promote ditolak karena alamat itu, jalankan di master: sudo dbpanel agent forget-replica %s`
  - P573 (new, not in the spec) `Sertifikat MySQL tidak bisa dipasang di replika %s, jadi sambungan replikasinya belum diperbaiki. Sebab: %s. Data dan akun replikanya tidak diubah. Perbaiki sebabnya, lalu tekan Ulangi.` (a client-certificate cause is followed by P532)
  - P574 (new, not in the spec) `Akun baru sudah dipasang di replika %s, tetapi sambungannya ke master %s belum terbukti dalam 1 menit. Pesan MySQL: %s. Akun lama, bila ada, belum dihapus. Perbaiki sebabnya, lalu tekan Ulangi. Bila pesan itu menyebut error 1236, buka halaman replika itu dan jalankan Resync ulang.`
  - P570 (new, not in the spec) `Perbaiki sambungan replikasi tidak tersedia untuk keadaan replika ini sekarang. Belum ada yang diubah. Muat ulang halaman replika ini untuk melihat keadaan terbarunya.`
  - P564 (new, not in the spec) `Sambungan replikasi %s sudah diperbaiki, tetapi perubahan belum diterapkan karena thread SQL berhenti. Lihat sebabnya di halaman replika itu.`
- [ ] Step: `go test -short ./internal/panel/... -count=1`, new tests with `-race`; PASS. Commit `feat(panel): repair a replica's link with one button`.

### Task 15: Panel — master page: accounts still there and accounts nobody knows

**Files:** Modify: `P/accounts.go`, `P/accounts_test.go`, `P/account_texts.go`, `P/promote.go` (`OnOnline`), `internal/panel/listener_impl.go` (daily pass), `H/handlers_audit.go` (label of `replica_account_unknown`: "Akun replika tidak dikenal terlihat"), `H/handlers_mysql.go` (`masterPage`, `masterDetail`), `W/master_detail.html`, web tests; README "Akun yang dibuat panel di master".

**Interfaces:** Consumes: `mysql.replicaAccounts`, `ReplicaAccounts`. Produces: `func (r *Runner) ReadMasterAccounts(ctx context.Context, masterID int64) error`; `func (r *Runner) MasterAccountNotes(topologyID int64) (owed, unknown []string)` (ready texts, from memory and store; no agent call while rendering).

- [ ] Step: write failing tests: `TestUnknownAccountReported` (agent lists `dbpanel_r9_0000abcd@10.0.0.9`, 1 session, no row → P549 with `'dbpanel_r9_0000abcd'@'10.0.0.9'` twice and `1`; no drop is sent; one audit row `replica_account_unknown`, not repeated on the next read); `TestOwedAccountShown` (row `hapus`, `dropped_on` ≠ master → P546 with name and `last_error`; an empty cause reads `agent master belum tersambung`); `TestAccountListUnreadable` (error → the last known notes stay and the page says nothing new; never "clean"); `TestAccountsReadWhen` (on the master's connect, daily, after create/drop/repair/promote; not on page view); `TestUnknownAfterRepairShowsNoSessions` (P549 with `0 sambungan aktif`).
- [ ] Step: implement; banner component: the existing `banner banner-warning` block, one per text, above **Replika**. A name in the table in state `membuat` is not unknown.
- [ ] Step: texts, exact:
  - P546 `Akun replika yang sudah dilepas masih ada di master ini: %s. Panel terus mencoba menghapusnya. Sebab terakhir: %s.`
  - P549 `Ada akun replikasi yang tidak dikenal panel di master ini: %s (%s sambungan aktif). Bila panel baru dipulihkan dari cadangan, buka halaman replika itu dan tekan Perbaiki sambungan replikasi. Bila tidak ada server yang memakainya, hapus sebagai root MySQL di master: DROP USER %s;`
- [ ] Step: `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -count=1`; PASS. Commit `feat(panel): show owed and unknown replica accounts on the master page`.

### Task 16: Agent and panel — the shared login becomes `dbpanel_cek` without any privilege

After Tasks 11 and 12 nothing replicates or clones with the shared account any more. This task renames it, removes its privileges and its old command on both sides in one commit, so no tree state mixes the names.

**Files:** Create: `A/check_account.go`, `A/check_account_test.go`, `A/check_account_real_test.go`. Modify agent: `A/pins.go` (`replUserName`, P101, `strictReplUser` rules), `A/users.go` (remove `mysql.createReplUser`, `replGrants`), `A/strict.go`, `A/peer.go`, `A/lifted.go`, `A/promote.go`, `A/promote_marker.go`, `A/promote_claim_gate.go`, `A/promote_lock.go` (P405, P459), `A/connections.go` (`serviceAccount`), `A/preflight.go`, `A/copy_accounts.go`, `A/repoint.go` (`repl_user` required), `internal/agent/cli_unlock_claimed.go` (P457), `internal/agent/cli_unlock_texts.go` (P413), `internal/proto/{accounts,mysql}.go`. Modify panel: `P/runner.go` (`replUser`), `P/repl_account.go`, `P/prepare_master.go`, `P/create_replica.go`, `P/controls.go`, `P/promote.go`, `internal/panel/redact/redact.go` (comment and test data). All tests naming `dbpanel_repl`, the table test files of the Global Constraints first (the rows of `mysql.createReplUser` become rows of `mysql.ensureCheckAccount`; its rows in `protectedCases` and the strict table stay protected). README: "Siapkan master", "Akun yang dibuat panel di master" (the spec's 5.2 table), "Keamanan" (`SHOW GRANTS`), `forget-replica`, unlock sections; Panduan likewise.

**Interfaces:**
- Consumes: ledger U-1, U-2; `makeCheckLogin` (Task 7).
- Produces: `const checkUserName = managedUserPrefix + "cek"` (replaces `replUserName`); `mysql.ensureCheckAccount` with `proto.EnsureCheckAccountParams{Password string}` → `proto.EnsureCheckAccountResult{Created bool; LoginOK bool}` (JSON `password`; `created`, `login_ok`); `proto.PreflightResult.LegacyAccounts []string` (`legacy_accounts,omitempty`, ready-quoted `'dbpanel_repl'@'%'`).

- [ ] Step: write failing agent tests:
  - `TestCheckAccountShape` (real): `SHOW GRANTS` is only `GRANT USAGE`, `REQUIRE SSL`, host `%`; on a replica it is created with `sql_log_bin=0` through the lift gate, `super_read_only` is ON afterwards and `gtid_executed` unchanged.
  - `TestCheckAccountExisting` (real): existing with the same password → `Created=false, LoginOK=true`; another password → `LoginOK=false`, nothing altered.
  - `TestCheckAccountCanOnlyLook` (real, the U-2 list): no `SELECT` on a user table, no dump, no binlog, no CLONE; the reads and the claim work.
  - `TestEnsureCheckAccountRoles`: allowed on master, replica, unassigned; quarantined only with root's approval; `mysql.createReplUser` is unknown.
  - `TestPromoteRefusesOldLogin`: `repl_user: "dbpanel_repl"` refused before anything changes; `mysql.repoint` without `repl_user` refused with `parameter repl_user wajib diisi`.
  - `TestConnectionsHideServiceAccounts`: `dbpanel_cek`, `dbpanel_r12_…`, `dbpanel_dump_…`, `dbpanel_klon_…` hidden; `dbpanel_repl` and `dbpanel_x` shown.
  - `TestListedAddressReusedNamesForgetReplica`: a listed host answers as another MySQL and refuses the login → P405, containing `sudo dbpanel agent forget-replica 10.0.0.5` with the listed host.
  - `TestNoOldLoginNameInCode`: no string literal in non-test Go files under `internal/` contains `dbpanel_repl` except P550, `LegacyAccounts` and the redact comment.
- [ ] Step: write failing panel tests: `TestPrepareMasterStopsOnLegacyAccount` (P550 in step 1 with `DROP USER 'dbpanel_repl'@'%';`, nothing sent afterwards); `TestPrepareMasterForeignCheckLogin` (`login_ok=false` in **Verifikasi** → stops with today's sentence and `DROP USER 'dbpanel_cek'@'%';`, whatever `TopologyMade` says; that field goes); `TestPrepareMasterLostLoginAnswer` (now: `created=false, login_ok=true` → **Ulangi** succeeds); `TestDetachLoginNotOK` (partial replica, `login_ok=false`: the detach goes on, the warning of the stopped detach is shown, never P490, since nothing was changed); `TestConnectEnsuresCheckLoginForEveryCopy` (CLONE, full, partial: `ensureCheckAccount` on the replica before `configureReplication`; `login_ok=false` or an error → P560, no `configureReplication`, state not `ready`).
- [ ] Step: implement. Every place that used the constant keeps its behaviour with the new name; do not touch marker, lease, claim or lock logic beyond the name. The marker's privilege on a never-existing database is the only grant this login ever carries.
- [ ] Step: texts:
  - P550 `Di server %s masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa menyalin data dari alamat mana pun, jadi Siapkan master berhenti sebelum mengubah apa pun. Bila tidak ada server lain yang memakainya, jalankan sebagai root MySQL di server itu: %s Lalu tekan Ulangi.`
  - P560 `Login pemeriksaan di replika %s belum bisa dipakai (%s), jadi replikasi belum disambungkan: tanpa login itu promote berikutnya akan ditolak. Tekan Ulangi. Bila tetap gagal, jalankan Buat replika dari awal untuk server ini.`
  - P101: `akun dbpanel_repl@'%%'` → `login pemeriksaan dbpanel_cek@'%%'`. P402, P405, P413, P457, P459, P490: only the account name changes (`akun replikasi dbpanel_repl` → `login pemeriksaan dbpanel_cek`, `login dbpanel_repl` → `login dbpanel_cek`). The stopped-detach warning begins with `Login pemeriksaan dbpanel_cek belum bisa dipakai di replika ini.`, which is true both when it could not be made and when its password differs.
- [ ] Step: run, in this order: `go build ./... && go vet ./internal/...`; `go test ./internal/proto/ -count=1`; `go test -short ./internal/panel/... -count=1`; the table tests; `realall ./internal/agent/ 'Unlock|Claim|Leftover'`; `realall ./internal/agent/drivers/mysql/ '<pattern>'` for each of `^TestCheckAccount|^TestEnsureCheckAccount|^TestConnections|^TestPromoteRefusesOldLogin|^TestNoOldLoginNameInCode`, `^TestPeer|^TestReadPeer`, `^TestClaim`, `^TestPromoteMarker|^TestLeftover`, `^TestLockForPromote|^TestListed`, `^TestUnlock`, `^TestPromote`, `^TestQuarantine`, `^TestRepoint`; `real ./internal/panel/ TestE2ECreateReplica TestE2EPromotePlanned TestE2EPromoteEmergency` and `realall ./internal/panel/ '^TestE2ESelective'`; the three scan tests untagged and with `-tags legacy62test`. All PASS with unchanged assertions apart from the name. Commit `feat: one privilege-free check login replaces the shared replication account`.

### Task 17: Agent and panel — refuse every unverified connection

**Files:** Modify: `A/peer.go` (`validatePeer`, `openPeerConnWire`), `A/replication.go` (`validateSource`), `A/repoint.go`, `A/dump.go`, `A/clone.go`, `A/quarantine.go`, `A/hold_release.go`, `A/promote.go`, `A/promote_lock.go`, `A/leftover.go`, tests, among them the parameters in `validSnapshot`, `validSource`, `sourceParams`, `registryParams`, `loadCommands` and the `params` map of `TestNoPanelCommandStopsPinnedMaster`, which must ask for verification to reach what they test; panel senders only where a test shows an unverified one; README.

**Interfaces:** Consumes: everything above; the constant of P529 (Task 5). Produces: `func refuseUnverified(cmd string, verify bool, ca string) error` in `A/peer.go`.

- [ ] Step: write failing tests:
  - `TestCommandsRefuseUnverifiedSource` (table over `mysql.configureReplication`, `repoint`, `dumpFrom`, `cloneFrom`, `lockForPromote`, `unlockPromote`, `promote`, `quarantine`, `leftover`, `startReplica` with a source): with verify false, and with verify true but no CA path, each answers P529 with its own name; the fake shows no dial, no statement, no pin or file change. `mysql.testSourceLogin` is not in this table: it takes its CA in `ca_pem` and refuses only an empty one (Task 5); `TestSourceLoginNeedsCA` stays green unchanged.
  - `TestReadPeerNeverSkipsVerification`: `ReadPeer` with `Verify:false` returns unreachable with P529's first sentence and a listener the test runs sees no connection.
  - `TestHandshakeProbeStillWorks`: `mysql.probeSource` (no login) is unchanged.
  - `TestPanelSendsOnlyVerifiedCredentials`: the panel's fake agents record every `PeerCred`, `SnapshotParams` and `ReplicationSourceParams` of the whole orchestrator test run; one with `Verify`/`VerifyIdentity`/`VerifyServerCert` false fails the test that sent it; an empty CA path fails it too, except in `mysql.testSourceLogin`, where `ca_pem` must be filled.
- [ ] Step: implement in the shared validators, so a new caller cannot forget it; remove the `skip-verify` and `SSL`-only branches. `mysql.quarantine` with an unverified credential is refused **before** anything changes and stays pending in the panel (Task 12). Prove it with `TestQuarantineRefusalKeepsLock`: an old master locked for a promote whose candidate is now writable gets such a quarantine; it stays read-only through the lock's expiry and a guard round, and a following verified quarantine succeeds.
- [ ] Step: tests that connect test servers without certificates get certificates through a shared helper `testmysql.WithPanelCert(t, inst, host) (caPath string)`; never an exception in product code.
- [ ] Step: run `go build ./... && go vet ./internal/...`; `go test -short ./internal/panel/... -count=1`; the table tests; `real ./internal/agent/drivers/mysql/ TestCommandsRefuseUnverifiedSource TestReadPeerNeverSkipsVerification TestHandshakeProbeStillWorks TestQuarantineRefusalKeepsLock`; `realall ./internal/agent/drivers/mysql/ '<pattern>'` for each of `^TestSourceLogin|^TestSetReplicationAccount`, `^TestPeer|^TestReadPeer`, `^TestClaim`, `^TestPromoteMarker|^TestLeftover`, `^TestLockForPromote|^TestListed`, `^TestUnlock`, `^TestPromote`, `^TestQuarantine`, `^TestRepoint`, `^TestDumpFrom|^TestClone`, `^TestLoadRule`; `real ./internal/panel/ TestE2ECreateReplica TestE2EPromotePlanned TestE2EPromoteEmergency TestE2EDeleteQuarantinedOldMasterStaysLocked`; the scan tests both ways; PASS. Commit `feat(agent): refuse sources whose certificate is not verified`.

### Task 18: Panel — remove Wajibkan pemeriksaan sertifikat TLS

**Files:** Modify: `P/runner.go` (`KindTightenTLS`, `resumeTighten`, `Tighten*` fields, cancel branch), `P/tls.go` (lines of `tightenStepNames` to the end of the job, `revertUnverified`), `P/gate.go`, `H/router.go`, `H/handlers_mysql.go`, `H/handlers_jobs.go`, `H/handlers_confirm.go`, `H/handlers_audit.go` (keep the label), `internal/panel/monitor/alerts.go`, `W/master_detail.html` (box `{{if .Tighten}}`), their tests, `internal/panel/e2e_browser_csp_test.go`; README and `W/panduan.html` (every mention; "Pemeriksaan sertifikat TLS" rows).

**Interfaces:** Consumes: `RepairOffer` (Task 14). Produces: gate texts `textG4f`, `textG4g` as P551.

- [ ] Step: write failing tests: `TestTightenRouteGone` (`POST /masters/1/tighten-tls` → 404; the master page has no `data-tighten`); `TestOldTightenJobStillShown` (a finished `tighten_tls` job and its audit row from an old panel render with their labels; an unfinished one is failed by `Resume` with the restart text and its `Ulangi` is not offered; a replica it left `paused` is started or un-paused as today, tested through `Resume`); `TestGateTLSNamesAnExitThatExists` (table over `RepairState`, replica `ready` and unverified: `RepairOffered` → P551 and the replica page renders the button; `RepairBusy` → P551a and an unfinished job is listed on `/jobs`; `RepairHeld` → P551b and the replica page renders its hold banner; `RepairOtherSource` → P551c and the page renders **Resync ulang**; `RepairOtherState` and `RepairNotNeeded` cannot occur for a replica `ReplicaUnverified` counts: the table proves it).
- [ ] Step: implement. Keep of `resumeTighten` only what the second test needs, inside `Resume`; delete the rest. Two or more red replicas: the fix of each, joined by a space. `tlsRow` asks `RepairOffer` for each red replica; an error is the row's error.
- [ ] Step: texts. P551, replica with the button: `Buka halaman replika %s dan tekan Perbaiki sambungan replikasi.` The other replica states (new, not in the spec): P551a, unfinished job: `Pekerjaan di %s belum selesai. Buka halaman Pekerjaan, selesaikan atau tunggu pekerjaan itu, lalu muat ulang halaman ini.` P551b, held: `Replikasi di %s sedang ditahan. Buka halaman replika itu dan ikuti langkah yang tertulis di sana, lalu muat ulang halaman ini.` P551c, no channel or another source: `Replikasi di %s tidak mengikuti master ini. Buka halaman replika itu dan jalankan Resync ulang.` P551, master: `Pasang sertifikat MySQL di halaman server master, lalu muat ulang halaman ini.`
- [ ] Step: `grep -rn "Wajibkan pemeriksaan" README.md web internal --include=* | grep -v _test` lists only the kept audit and job labels; `go test -short ./internal/panel/... -count=1`; `realall ./internal/panel/ '^TestE2EBrowser'`; PASS. Commit `feat(panel): certificate verification is no longer a separate step`.

### Task 19: Agent and panel — replicas that did not answer when the lock was set

**Files:** Create: `A/promote_unanswered.go`, `A/promote_unanswered_test.go`. Modify: `A/promote_lock.go`, `A/promote_unlock_sign.go`, `A/promote_files.go`, `internal/agent/cli_unlock_claimed.go` (shown list), `internal/proto/mysql.go` (`LockForPromoteResult`), `P/promote.go` (P553), the claim text test's source list; README and Panduan ("Master tetap terkunci").

**Interfaces:**
- Consumes: `readReachableAt`, `readListedSign`, `listedVerdict`, `peerOwnWrites`, `keepLock`, `listedKept`, `ForgetLockHost`, `dialAt`; P554 exits exist already.
- Produces: `PromoteLock.Unanswered []UnansweredPeer`, `type UnansweredPeer struct{ Key string; Addrs []string }`, JSON `unanswered,omitempty` as `[{"key":"10.0.0.5:3306","addrs":["10.0.0.5"]}]`; `proto.LockForPromoteResult.Unanswered []string` (`unanswered,omitempty`); `func readUnanswered(ctx context.Context, cred proto.PeerCred, list []UnansweredPeer, db *sql.DB, sign string) (verdicts []unansweredVerdict, held *heldReplica, err error)`.

- [ ] Step: write failing tests:
  - `TestLockRecordsUnanswered` (fake peers): host silent on every port → every pair recorded with the addresses tried; host refusing on 3306 but answering on 3307 → not recorded; the candidate itself never recorded; a name that does not resolve → recorded with no address; the lock is still taken; the result carries the keys.
  - `TestUnansweredNeverCut`: more pairs than the existing read limit → the lock is refused with the existing limit text, nothing is locked.
  - `TestUnansweredVerdicts` (table, on each of `guardExpired`, `unlockPromote` and the second read under the sign):

| Second read of the address | Master | P554 second fill |
|---|---|---|
| `read_only` OFF, or ON with `super_read_only` OFF | stays locked | `bisa ditulis` |
| read-only, holds transactions this master lacks | stays locked | `punya transaksi sendiri` |
| login refused | stays locked | `menolak login pemeriksaan` |
| certificate not accepted | stays locked | `memakai sertifikat yang tidak dikenal` |
| read-only, nothing of its own | opens | |
| silent again | opens, slog line names it | |
| own-transaction comparison fails | stays locked (the round's error, as for the candidate) | |

  - `TestUnansweredSignHeld`: the peer's sign is held → lock kept through the existing `listedKept.Held` path.
  - `TestForgetReplicaRemovesUnanswered`: `ForgetLockHost("10.0.0.5")` removes its entries; the next guard round opens.
  - `TestOldLockFileWithoutUnanswered` and `TestLockFileRoundTripUnanswered`.
  - `TestUnansweredReadsInParallel`: as many silent pairs as the limit allows are all read within one guard round (in parallel, `peerTimeout` each) and the master opens in that round. A pair that was dialed and timed out is silent; a pair that was never dialed (context ended) keeps the lock for that round only.
  - Panel `TestPromoteLogsUnanswered`: P553 in the job log with the names; empty list → no line.
- [ ] Step: implement. An address with no recorded IP is resolved again at the second read. The unanswered list is read on every self-opening path right where `Readable` is read, first before the sign and again under it. A server that is writable *and* holds this master's transactions is not auto-quarantined through this list: P554 keeps the lock. Root's `unlock-master` shows these hosts in the sentence that lists the replicas; it has no login to read them.
- [ ] Step: texts, exact:
  - P553 `Replika yang tidak menjawab saat master dikunci: %s. Bila promote ini batal, master membacanya sekali lagi sebelum dibuka untuk ditulis.`
  - P554 `master tetap terkunci: server %s tidak menjawab saat kunci dipasang dan sekarang %s. Pastikan server itu tidak menerima tulisan aplikasi. Bila server itu bukan lagi replika master ini, jalankan di master ini: sudo dbpanel agent forget-replica %s. Bila Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent unlock-master`
- [ ] Step: `realall ./internal/agent/drivers/mysql/ '<pattern>'` for each of `^TestUnanswered|^TestLockRecordsUnanswered|^TestForgetReplica|^TestLockFile|^TestOldLockFile`, `^TestLockForPromote|^TestGuard|^TestListed`, `^TestUnlock`; `realall ./internal/agent/ 'Unlock|Forget'`; `go test -short ./internal/panel/... -count=1`; scan tests both ways; PASS. Commit `feat: read silent replicas again before a canceled promote opens the master`.

### Task 20: End-to-end proof with real servers

**Files:** Create: `internal/panel/e2e_5c_test.go`. Modify: `internal/panel/e2e_helpers_test.go` (helpers only), `internal/panel/e2e_replaccount_test.go` (names).

**Interfaces:** Consumes: `startE2EPromoteTopologyOnly`, `createReplica`, `startPromote`, `rebuildOldMaster`, `uiClient`, `testmysql.HostIP`, `DialFrom`. All replicas share one IP on the test machine, so accounts differ by name only. An address change is simulated truthfully for the master: on the master `RENAME USER '<name>'@'<HostIP>' TO '<name>'@'192.0.2.10'`, the row's `host` and `agent_ip` set to `192.0.2.10`, then `KILL` the Binlog Dump session; the replica gets a genuine 1045.

- [ ] Step: write the tests, each with `skipWithoutE2E`:
  - `TestE2E5cCreateReplicaAccounts`: Siapkan master, then three replicas (CLONE, forced full dump, partial). For each: `SHOW REPLICA STATUS` has `Source_User` = its own `dbpanel_r<id>_…`, IO `Yes`, `Source_SSL_Verify_Server_Cert=Yes`; the master's account row is bound to `HostIP`; `SHOW GRANTS` as in Task 3; no `dbpanel_repl`, `dbpanel_klon_…` or `dbpanel_dump_…` left on any server; `dbpanel_cek` logs in on all four.
  - `TestE2E5cStolenPassword`: read the replica's `User_password` from `mysql.slave_master_info` as root. From `127.0.0.2` (`DialFrom`) → 1045. From `HostIP` it logs in but `SELECT` on a user table and CLONE are refused. `dbpanel_cek` can read no data, no binlog, no CLONE.
  - `TestE2E5cDetach`: detach a running replica: account gone, no Binlog Dump of it, the stolen password refused from `HostIP` too, `super_read_only` ON, role pin released. Then stop MySQL and agent of a second replica *and* the master's agent, detach (P547 second form), start the master's agent → account gone; start the replica → no channel, pin released, still read-only, P561 gone.
  - `TestE2E5cPlannedPromote`: promote the full replica; no login refusal in any log; the remaining replicas are `ready` on the new master with the **same** account names, verified; writes arrive on both; the candidate's own account is gone; rebuild the old master, it gets a new account.
  - `TestE2E5cEmergencyPromoteToPartial`: with an additional full replica and one account dropped while the candidate was behind: after the promote all replicas connect without an operator step, the dropped account is gone on the new master, no replica's SQL thread stopped (U-11).
  - `TestE2E5cAddressChange`: simulated change → page shows the banner and the button; press it → job succeeds, relay log kept, all rows present, one account left. Second part: change again, then a planned promote of another replica *before* the button: this replica cannot be chosen as candidate (P568) and ends connected to the new master after **Arahkan sekarang**.
  - `TestE2E5cCertFailureFailsJob`: the master's certificate directory made unwritable for the agent's install (or an application account with `REQUIRE X509`) → Siapkan master fails with P530/P532, no `dbpanel_cek`, no unverified replication anywhere; fix, **Ulangi**, success. On a replica: P531, `SHOW REPLICA STATUS` empty.
  - `TestE2E5cTightenGone`: no button, `POST …/tighten-tls` → 404, a new topology is verified from the start.
  - `TestE2E5cOldAgent`: an agent that answers `unknown_command` to the commands of Tasks 3 to 7 (add an `omit []string` field to `e2eAgent` that leaves them out of the registry; test helper only) → Buat replika fails in **Buat akun replikasi** with P556 and the target's data is intact.
- [ ] Step: run the new tests with `realall ./internal/panel/ '^TestE2E5c'`, then **every** end-to-end test of the package, since all its files were touched by this plan: `go test -list '^TestE2E' ./internal/panel/` gives the names; run them with `real ./internal/panel/ …`, in as many commands as the 10-minute limit needs, and list each name with its result in the report. PASS. A failure here is a product bug: fix it in the owning file with a focused test, or report it.
- [ ] Step: commit `test(e2e): per-replica accounts and mandatory certificate checks`.

### Task 21: Source guards, remaining documents and the risk inventory

**Files:** Create: `internal/panel/source_guard_5c_test.go`. Modify: `README.md`, `W/panduan.html`, `docs/superpowers/security/2026-11-10-inventaris-risiko.md`, `H/guide_readme_test.go` (`quotedTexts`).

- [ ] Step: write `TestSourceGuards5c` (AST scan of non-test Go files under `internal/`), with one failing fixture per rule: no composite literal or assignment `Verify: false`/`VerifyServerCert: false`/`VerifyIdentity: false`; no string `skip-verify`; no `REQUIRE NONE` in a statement for a managed account; no call of slog, `jr.logf`, `auditAccount` or `AddAuditRecord` with an identifier or field whose name contains `Password`, `password` or `PasswordEnc`.
- [ ] Step: write `TestP529ToP574Quoted`: every constant P529–P574 (with P551a, b, c) is in README (through `quotedTexts`), and for each button a text names (**Ulangi**, **Pasang ulang agent**, **Pasang sertifikat MySQL**, **Perbaiki sambungan replikasi**, **Arahkan sekarang**, **Lepas replika**, **Buat replika**, **Resync ulang**, **Promote**) the label exists in a template; follow `TestP472NamedExitsExist` (render the page in the state that shows the text and look for the button).
- [ ] Step: README, what earlier tasks have not already changed: "Akun yang dibuat panel di master" holds the four-account table; "Keamanan" loses the bullet about topologies without verification, the skipped-replica bullet follows Task 19, and names `mandatory_roles` (its privileges also stick to `dbpanel_cek`), NAT, DHCP, CLONE checking the CA but not the name, the quarantined old master still holding accounts, and that `panel.key`, `panel.db` and the MySQL CA must be backed up together; the `forget-replica` section loses the sentence that the password is sent to whoever answers and gains P555; the agent-reinstall section loses "melewati tahap sertifikat" and its step 4. Panduan: the same facts where it carries those sections.
- [ ] Step: risk inventory. In "Status" style of the existing rows, reason in one sentence, reference `Rencana 5c`:

| Row | New status |
|---|---|
| R-038, R-039, R-111, R-025 | tertutup |
| R-140 | tertutup untuk dump dan replikasi, sebagian untuk CLONE (R-218) |
| R-108, R-118, R-018, R-110 | sebagian, with the spec's remaining case |
| R-098 | tetap, sengaja |
| R-033, R-202 | sisa "akun lain" tertutup |

  New rows in the table's column order (id, risk, consequence, source, exit, severity, status): **R-217** replica reports a false address during repair (Sedang); **R-218** CLONE checks the CA, not the name; exit **Paksa dump** (Sedang); **R-219** quarantined old master keeps other replicas' accounts; exit rebuild or power off (Sedang); **R-220** NAT shares the address; exit own address (Rendah); **R-221** DHCP address change stops replication until the button; exit fixed address, **Resync ulang** when too late (Sedang); **R-222** expired certificate or wrong clock stops the next connection; exit the 14-day warning, **Pasang sertifikat MySQL**, clock (Sedang); **R-223** leaked `dbpanel_cek` password can exhaust connections or hold the claim marker; exit `unlock-master`, kill its sessions, firewall (Sedang); **R-224** a compromised panel can still create accounts, copy data and issue certificates (Tinggi, diterima). Update the document's date line and the counts it states.
- [ ] Step: `go test -short ./internal/panel/... -run 'TestSourceGuards5c|TestP529ToP574Quoted|TestGuide|TestReadme|TestNoPlanID|TestP472' -count=1`, whole `internal/panel/web`; PASS. Commit `docs: per-replica accounts, mandatory certificates and their remaining risks`.

---

## STOP conditions

Stop, change no product code, and report BLOCKED with the evidence when:

1. U-1: only some of `CREATE USER`, `GRANT`, `DROP USER` are skipped on a filtered replica → designer.
2. U-2: a privilege-free account cannot do a needed read, lock or claim, or is *not* refused a dump, the binlog or CLONE → owner (T1 reopens).
3. U-3: `REPLICATION SLAVE` alone does not carry GTID replication → designer (never widen the replica account).
4. Any measured answer outside the two columns the plan handles → designer.
5. A text names a button or command that does not exist in the state in which it shows → designer.
6. Any path needs to lift `super_read_only` on a locked or quarantined master → designer.
7. Task 16 or 17 needs a changed assertion (beyond the account name or a test certificate) in a promote, claim, lease or marker test → controller; the guard logic is not to be adapted to the test.
