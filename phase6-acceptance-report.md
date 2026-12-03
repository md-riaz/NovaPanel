# NovaPanel Phase 6 acceptance — issue #64

Date: 2026-12-01
Base tested: `origin/main` `4b04d0f2d1c190ab9fa1855f2edbf240edf9181e`
Acceptance/fix commits: `36c2068b1ed644755f3ae9f39bd27362b6993683` (content verification) and `d3aa255` (restore lab)
Draft fix: https://github.com/md-riaz/NovaPanel/pull/179
Issue: https://github.com/md-riaz/NovaPanel/issues/64

The worktree started clean at the exact current `origin/main`. GitHub's current-main gate is green at https://github.com/md-riaz/NovaPanel/actions/runs/46549269410: `make ci` (build, format, vet, staticcheck, all Go tests, architecture tests including negative fixtures, Python backstop, govulncheck, systemd verify) and the integration job both passed.

## Verification matrix

| Row | Status | Evidence |
|---|---|---|
| 0 Repo lifecycle | PASS (focused Linux contract test) | Current tests cover stable ULID/sealed-secret replay, exact-password `cat config`, failed/pending/ready presentation and legacy fail-closed readiness: `TestRepoCreateListDeleteAndClaim`, `TestInitAcceptsExistingRepoOnlyAfterPasswordVerification`, `TestInitRefusesExistingRepoWithDifferentPassword`, `TestInitExitCodes`, `TestRepoReadinessTracksCreateJobAndFailsClosedForLegacy`, plus backup admission readiness tests. Focused container suite passed. Implementation PR: https://github.com/md-riaz/NovaPanel/pull/174. |
| 1 Backup | PASS (real disposable Restic + focused test) | Restic 0.20.0 local repository: path backup passed; an injected `mysqldump` exit 42 made Restic exit 1 and left zero snapshots; successful DB stream then produced a snapshot. The deterministic client test separately injects Restic exit 3 and proves failure, stale-lock behavior and no password argv. |
| 2 Verify | PASS on fix head | Restic 0.20.0 structural `check` passed; every subset `1/7` through `7/7` passed; scratch restore with `--verify` plus recursive `diff` passed. A transient acceptance test injected all seven `agent.Clock` day values into `backupVerifyExec` and observed exactly `1/7`…`7/7` (pass). Base main only checked restored-root existence; head `36c2068` adds Restic's content-verifying `restore --verify` and pins the argv. |
| 3 Restore | PASS (real disposable MariaDB + Restic lab) | `TestBackupRestoreDisposableLab` drives the normal `rpc.Server.Dispatch` → queued job → `ExecuteJob` path. It rejects a wrong typed confirmation, records a pre-restore safety dump, rejects a malformed Restic snapshot before live-table swap while the sentinel remains `41`, then mutates the sentinel to `99` and proves a valid scratch swap restores `41`. The runner builds the test on Go 1.27.4 with pinned Restic 0.20.0, creates a real MariaDB container with `--network none`, no ports, all capabilities dropped, `no-new-privileges`, resource limits and tmpfs data, and removes the container/image afterward. |
| 4 Firewall | PASS (reused real lab + current focused tests) | PR #167 records an isolated `NET_ADMIN`, `--network none`, real-UFW lab proving SSH/80/443 pinning, omitted-rule removal, confirmation and direct revert restoring snapshot/default policy/SSH: https://github.com/md-riaz/NovaPanel/pull/167. The firewall core is unchanged since its merge; current-head focused planner/deadman/recovery/sweep tests passed. Live systemd timer firing remains explicitly deferred in that evidence. |
| 5 Repo lock | PASS (deterministic Linux contract test) | `TestBackupDBStreamCommandFailureLockRetryAndSecrets` passed exit-11 → plain `unlock` → one retry and second-lock failure. Source search found no `--remove-all`; production emits only `unlock`. |
| 6 Self-backup | PASS (focused Linux contract test + documented recovery order) | `TestPanelBackupOwnerOnlyMissingRepoStagingAndSecretAbsence` passed: WAL-consistent panel DB snapshot, agent config, seal key and ACME key staging, 0700/0600 custody, cleanup, and password absence from bundle/durable surfaces. Restore order and out-of-band recovery password are canonical in Phase 6. Implementation PR: https://github.com/md-riaz/NovaPanel/pull/176. |
| 7 Updates/audit/job shape | PASS (focused Linux contract test) | Update tests passed verify-before-parse, anti-rollback, good signed manifest/apply, defensive unpack, symlink rollback/recovery, authz/MFA and scheduling/audit. Registry architecture tests passed mutating-job versus sync-read attributes for all Phase 6 verbs; dispatcher/audit coverage passed in current CI. Implementation PR: https://github.com/md-riaz/NovaPanel/pull/173. Production trust anchor remains owner custody and unset builds correctly fail closed. |

## Commands executed

Focused Linux contract suite (exit 0; all seven packages `ok`):

```sh
go test ./internal/restic ./internal/firewall ./internal/update ./internal/database ./internal/store ./internal/jobs ./internal/verbs \
  -run 'Test(Repo|Backup|Restore|Verify|Init|Firewall|Plan|DryRun|Reconcile|Deadman|Snapshot|Update|Check|Apply|Panel|Expected|Swap|Validate|RunningRestore|QueuedRestore|Status)' -count=1
```

Injected-clock acceptance (transient test, not retained; exit 0):

```sh
go test ./internal/verbs -run '^TestPhase6AcceptanceInjectedClockCoversAllReadDataSubsets$' -count=1 -v
```

Real Restic 0.20.0 disposable lab (exit 0):

```sh
restic init
restic backup "$source" --host phase6-acceptance --tag phase6-acceptance
restic check
for n in 1 2 3 4 5 6 7; do restic check --read-data-subset="$n/7"; done
restic restore latest --target "$scratch" --verify
diff -r --no-dereference "$source" "$restored"
```

Failure-aware stream lab (exit 0 assertions):

```sh
restic backup --json --stdin-filename demo.sql --stdin-from-command -- mysqldump --single-transaction --routines --triggers --events demo
# injected mysqldump exit 42 => Restic 0.20.0 exit 1; snapshots remained []
# client unit injects exit 3 => failure, as required by the contract
```

Content-verification fix validation (exit 0):

```sh
go test ./internal/restic -run '^TestVerifyRunsStructuralSubsetAndRestoreComparison$' -count=1 -v
restic restore latest --target "$scratch" --verify
diff -r "$source" "$restored"
```

Disposable full restore drill (exit 0):

```sh
python tools/phase6_backup_restore_lab.py
```

The successful exact-lab-commit evidence bundle was `C:\Users\vm_user\AppData\Local\Temp\phase6-restore-3xm23ml3`: `commands.log` records `--- PASS: TestBackupRestoreDisposableLab` and `exit=0`; `result.txt` records typed-confirm, safety-snapshot, malformed-restore sentinel preservation, and successful scratch-swap passage; `container.json` records the network and privilege isolation.

Linux focused validation also passed:

```sh
go test ./internal/verbs -run '^TestBackupRestoreDisposableLab$' -count=1
go test ./internal/restic -count=1
go test ./internal/jobs -run '^TestReconcileContendedLockYieldsWorker$' -count=10
```

GitHub run https://github.com/md-riaz/NovaPanel/actions/runs/46557389696 failed only `TestReconcileContendedLockYieldsWorker/parent` with `reconcile did not retry`; the integration job and every other unit package, including `internal/restic`, passed. Ten consecutive Linux executions of the exact fairness test passed, and the failing branch diff did not touch jobs/reconcile, so this is an unrelated timing flake rather than a Phase 6 acceptance regression.

## Blockers

None. The acceptance lab exposed no production implementation gap, so the closure adds only opt-in test/lab evidence and does not change the restore implementation.

No production services or data were used. All Restic repositories, credentials, source data and restore directories were ephemeral, and all containers used disposable data only.
