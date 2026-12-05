# NovaPanel Next: parallel Starter implementation spec

**Scope:** finish and verify the existing Laravel Go Starter for one owner-managed VPS. This is not shared hosting, a rewrite, a migration from the old panel, or a feature expansion. The older prototype’s Phase 8 code was never a runnable product. Its specification is not authoritative for Next.

- [01 · Work phases and ownership](01-worker-phases.md)
- [02 · Acceptance and release gates](02-acceptance.md)
- [03 · Worker prompt and evidence templates](03-worker-handoff.md)
- [Issue #183 · tracker, checks and run evidence](https://github.com/md-riaz/NovaPanel/issues/183)

## What to read, and which source wins

| Question | Source |
| --- | --- |
| What is included, who owns it, what must pass? | This phase spec and #183. A scope change needs a written decision before implementation. |
| How does the app compose services and protect operations? | [Next architecture](../architecture.md), [public OpenAPI](../../../next/openapi.yaml), [Jobs contract](../../../next/internal/jobs/README.md), [host runtime contract](../../../next/internal/hostruntime/README.md). |
| How should the interface look? | [NovaPanel dashboard prototype](../../prototypes/novapanel-dashboard.html): visual/design reference only, not demo data, runtime code or APIs. hPanel case study is a usability reference, not a layout target. |
| Which framework APIs may we use? | [Pinned offline Laravel Go v0.2.0 docs](../references/laravel-go/README.md) and the pinned dependencies/tests. Note material gaps rather than inventing a parallel framework. |
| How do we run it or change an install? | [App README](../../../next/README.md), [installer and Docker lab](../../../next/INSTALL.md). |

## Baseline, not a clean slate

The last app/lab baseline when this spec was written was [`79485db`](https://github.com/md-riaz/NovaPanel/commit/79485db911c3fc9fbe1cf67db4c2c4b4182e50a8). Always fetch the canonical `next/laravel-go` tip before creating worktrees and record the exact base; do not silently substitute an old SHA. The app already has owner login, Static/PHP deployments, typed jobs and operational endpoints. Preserve them and close gaps; do not implement them again.

[Previous Docker attempt](https://github.com/md-riaz/NovaPanel/actions/runs/47529012576) passed auth, real Static/PHP, isolation, crash recovery, rollback, log redaction and backup creation, then failed on the domain-collision recovery fixture. The fix has a focused real Nginx smoke check, not a full rerun. Restore, test-CA TLS, removal, notification recovery across an actual container restart, prototype UI and live VPS are not accepted. Save evidence against the actual candidate SHA; a prior partial pass is not an inherited release pass.

## Boundaries for every worker

- One composition root; Laravel Go routes, policies, sessions, validation, templates, SQLite transactions and migrations where relevant. Use the existing typed outbox; do not add a parallel queue merely to tick a framework checklist.
- Keep web and worker unprivileged. Only the narrow local executor owns required host effects. No old verb registry, generic RPC/shell endpoint, app loopback REST, user-provided executable config, dynamic privileged plugins, extra daemon dependencies, or runtime Node.
- Nginx owns public HTTP/S, with private per-site PHP 8.3 FPM. Standalone Static/PHP only in Starter. Modules add capabilities without installing every runtime on every VPS.
- HTML uses session and CSRF; integrations use scoped bearer credentials and the same typed services. Keep the existing public contract, private file ownership, CSP, local assets, and secret-safe outputs. Use synthetic data for evidence.
- Post-Starter only: modular runtime/catalog and optional services, GitHub App deployment, WordPress/Laravel recipes, Apache/OpenLiteSpeed proxy backends, other app runtimes and databases. Give each later module its own scope and lifecycle contract. Do not block Starter on them.
