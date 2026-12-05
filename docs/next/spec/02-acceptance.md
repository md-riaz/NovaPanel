# 02 · Acceptance and release gates

An implementation commit, a focused smoke and an end-to-end pass are different evidence. Use **pass / fail / blocked / not run** per row, with SHA, environment and link. A worker's personal baseline is not the integrated release baseline. Record first failure and last verified checkpoint. Keep CI, UI and VPS gates independently visible in #183.

## Per-worker gates (before integration)

1. Work from the lead's exact base. Compare diff to ownership, review regressions for every touched path, and preserve unrelated edits. Record dependencies or migration proposals; do not assign an uncoordinated migration number or change a published migration.
2. Run pinned asset build and the relevant normal/preview Go test/vet/build from a clean export. For shell/Python changes run syntax and applicable unit checks. Describe skips explicitly, including a runner that cannot create Unix sockets. Use manual or synthetic tests only to prove what they actually exercise.
3. Hand over exact commands, code paths, red/green evidence for each fix, screenshot links where relevant, and unverified rows. No worker pushes an acceptance tag or calls a hosted workflow.

## UI gate (parallel)

Use the regular signed-in app with disposable real SQLite where possible. Preview-only examples must be labelled separately. Capture Overview, Site Manage and an open Jobs drawer in light and dark at **375px and 1440px**. Compare side by side with the NovaPanel prototype, documenting deliberate changes. Click and use only the keyboard to verify mobile nav, drawer focus, Escape and focus return. Check horizontal fit, readable status and empty/unavailable states, a real queued or completed job linked to its detail, usable direct `/jobs` without JS, and no CSP/JS console regressions. Check that closing the drawer stops polling, focus survives a refresh, and signing out in a second tab triggers the intended signed-out behavior instead of swapping login HTML into the drawer. Verify guard/no-store in HTTP tests, and existing create/review/auth/navigation flows still work.

## Integrated Docker preflight (required before the one-shot run)

- On an **authorized disposable Docker engine only**, use the committed [INSTALL lab instructions](../../../next/INSTALL.md#disposable-docker-gate). Build from a clean archive of the exact integrated candidate; run the regular binary with real Nginx, PHP 8.3 FPM, and executor in the isolated Ubuntu 24.04 lab. Use synthetic test domains/data, no public ports or host binds, and only owned labelled resources. Never use a shared production Docker engine.
- Read the whole scenario as a sequence before executing it. For every test fixture, know what removing its file leaves **in the running daemon**, then explicitly observe the restored runtime. For changes across disk, process and database state, validate both the stored state and the response the operator sees. Do not change expectations to hide failures.
- Run **all** scenario rows on the same integrated image and include the restart section. Do not splice multiple partial passes:

| Order | Required observation in real lab |
| --- | --- |
| A · Boot and guard | Exact SHA and clean regular image; migrations, owner bootstrap, sign-in, CSRF, scoped/revoked tokens, restricted process identities and engine configuration. |
| B · Runtime and recover | First Static/PHP serving; cross-site restrictions; no mutation of unmanaged vhosts; crash during config publication reuses the stable job and staged release; deliberate post-reload probe failure restores the previous live content, descriptor and config. |
| C · Domain, logs and backup | Redacted and isolated logs; backup creation; intent replay and duplicate delivery without duplicate host effect. Deliberate domain collision rejected and prior site retained; remove lab fixture, reload and observe the default vhost before retry; successful domain move and restore to the current domain. Wrong-site restore stays denied. |
| D · DNS and TLS | DNS readiness, test CA issuance and HTTPS; renewal must actually change the served certificate while content remains available. No public CA or provider DNS modifications. |
| E · Removal and persistence | Removal leaves independent backup and denies site access/restore; failed post-commit notification recovery survives actual container restart; stable job ID on replay, existing site content and cert retained, restore still works. Verify cleanup removes only owned resources. |

Evidence: candidate SHA, engine/OS/Go/Node, commands, sanitized output, per-row pass/fail, source of archive, safe test artifacts and cleanup. A real-Nginx smoke is not the full local preflight; Docker does not replace systemd boot/reboot evidence. If no authorized disposable engine is available, record **blocked** and stop; do not use the official hosted acceptance job as a debugging loop.

## GitHub one-shot acceptance (maintainer/lead only)

Only after clean integrated checks and a **complete disposable preflight pass on the same exact SHA**: freeze and verify canonical tip, confirm no earlier attempt, and obtain maintainer authorization for the tagged SHA. The [one-shot workflow](../../../.github/workflows/next-docker-acceptance.yml) is triggered only by the matching lightweight `novapanel-docker-<full-sha>` tag. Do not move/delete/recycle the tag, rerun a failed SHA, or advance the tip before the workflow verifies its candidate. Archive the run and artifact links. A failure returns to local diagnosis and a new verified candidate, not repeated hosted exploratory runs. Dot reviews evidence and updates #183; do not mark anything green on a queued or failed run.

## Live VPS release (P7, separate authorization)

Use a disposable dedicated Ubuntu 24.04 VM, an approved test domain and a restore point. The lead verifies clean install and actual systemd units, first owner bootstrap, real Static/PHP, reverse-proxy/listener decisions, DNS and public ACME, hard reboot with correct persisted state, reinstall/upgrade and compatible rollback or coherent snapshot recovery. Use test/staging CA first; do not touch customer workloads. Retest at least login, serving, jobs, logs and restore after restart. Hand back exact SHA, host/OS summary (no secrets), output/links, what boot and rollback methods really ran, and remaining release blockers. Keep live acceptance unchecked if VM or domain is unavailable. Only the maintainer decides rollout.
