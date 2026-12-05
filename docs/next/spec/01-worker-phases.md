# 01 · Worker phases and ownership

Phase identifiers are ordered dependency gates, not a requirement to finish every lower number before starting work. **P0 first, then P1–P5 in parallel; P6 integrates; P7 is separate live VPS acceptance.** A worker may start contract review, local reproduction and focused tests immediately after P0, but must wait for an approved interface change before crossing another worker's boundary. This schedule is for finishing existing code, not starting each subsystem from zero.

| Phase | Exclusive owner and paths | Start / finish dependency |
| --- | --- | --- |
| **P0 · Freeze contracts and base** | Lead: canonical branch, shared interfaces in `next/internal/control/`, composition root in `next/internal/bootstrap/`, `next/openapi.yaml`, shared docs and evidence checklist. | Before worktrees: record base SHA and give each numbered assignment to one worker. Check exact baseline, APIs, remaining evidence and known blockers. |
| **P1 · Console UX** | UI: `next/internal/shell/`, `next/internal/dashboard/`, `next/assets/` and UI/browser tests. | Starts after P0. Uses existing typed reads; any new service contract goes through lead. Can run with real local SQLite without waiting for Docker. |
| **P2 · Runtime, config, recovery** | Runtime: `next/internal/hostruntime/config_linux.go`, `server_linux.go`, `state_linux.go` and runtime-specific tests. | Starts after P0. P3 supplies typed cases for managed content/TLS, not edits to journal/reload code. |
| **P3 · Site operations** | Operations: `next/internal/hostruntime/content_linux.go`, `network_linux.go`, `next/internal/sites/` and separate ops tests. | Starts after P0; unit/focused work parallel with P2/P4. Black-box proof uses P2's final lifecycle behavior and P4's durable job semantics. |
| **P4 · Durable Jobs and identity** | Control plane: `next/internal/jobs/`, `next/internal/identity/` and dedicated package tests. | Starts after P0. Preserve public/typed contracts used by P1–P3; only coordinate additions if necessary. |
| **P5 · Installer and custody** | Packaging: `next/deploy/`, `next/INSTALL.md` and deploy-specific tests. | Starts after P0; coordinates IDs, permissions and boot order with P2/P4. Confirms Docker-compatible packaging inputs, not VPS acceptance. |
| **P6 · Integrated, disposable lab** | Lead/integrator: `next/lab/`, CI workflow, merge order, exact-SHA evidence and #183 reporting. | Prepare fixtures in parallel after P0; final acceptance after both individual workstream sign-off and integration. Do not start hosted acceptance during development. |
| **P7 · Live VPS release** | Maintainer/lead, not a feature worker. | Requires P6 pass, UI evidence, owner-approved dedicated test VM and test domain. Separate gate; Docker success is not permission for production rollout. |

If a fix needs another owner’s file, send the proposed signature/behavior and failing evidence to that owner and the lead. The lead makes or explicitly delegates the smallest coherent shared change. Workers must not independently edit `scenario.py`, the workflow, composition root, OpenAPI, installer, or a shared migration. Put proposed lab checks in your handoff or a separate worker-owned test file, not overlapping edits. Use isolated local worktrees from one recorded base; no parallel permanent Laravel branches or automatic publishes. Lead brings reviewed changes back sequentially into `next/laravel-go`.

## P0 · Baseline and interface lock

Record canonical base, pinned Go/Node/npm/Laravel Go, current known failure, and exact API/job/site states relied on by workers. Publish a path ownership table update if it conflicts with the actual tree. Contract changes require a compatibility note and tests; new migration design requires approval and coordination. The old panel is not a valid baseline. **Exit:** every assignment has explicit files, inputs, outputs and independent tests; no ambiguous shared-owner files.

## P1 · Prototype UI without backend rewrites

- Desktop sticky topbar, persistent left nav, Server Overview, Site Manage and global background Jobs drawer. At mobile width, accessible drawer, readable cards/forms and usable navigation. Preserve the prototype's light/dark design tokens and existing working site actions.
- Owner-only Overview uses current typed site/job reads, real statuses and links. Distinguish empty, unavailable and healthy. Do not substitute the panel’s `/up` for Nginx/FPM health or invent host telemetry. No privileged read expansion.
- Jobs drawer: reuse stable IDs and detail links; authenticated bounded HTMX fragment with no-store. Poll only when open; retain full-page `/jobs` without JavaScript. Stop on sign-out/expiry without inserting a full login page into the drawer; offer a full-page sign-in path or redirect at the top level. Refresh must not strand keyboard focus. Keep CSRF/CSP protections and use local assets.
- **Exit:** HTTP tests, real regular-app SQLite smoke, browser screenshots listed in [acceptance](02-acceptance.md#ui-gate-parallel), actual checks for empty/populated/failure states. No expectation of finishing integrations or inventing unsupported actions.

## P2 · Runtime lifecycle and rollback

- Preserve stable site and job IDs, managed ownership checks, Nginx config ordering, isolated private FPM sockets, the last working release, and the crash journal. For each fixed path, identify old/new disk state, old/new running daemon state, and the observable probe that distinguishes them.
- Cover first Static/PHP deploy, existing configured site cold boot, pre-reload config failure, post-reload health failure, death during publish, and replay. Restore only owned configs; never change an unrelated vhost. For collision scenarios distinguish intentional rejection from successful retry after fixture removal and actual daemon reload.
- **Exit:** targeted real Nginx/FPM or explicit blocked cases; crash and rollback assertions verify prior bytes, live site response, same job ID/release and cleanup. Do not weaken checks to pass a fixture.

## P3 · Complete site operations evidence

- Existing typed flows: domain change → continue serving content; restore → recover owned files without reapplying old domain, certificate or database state; DNS ready/not ready → actionable result; test CA issue/renewal → reachable HTTPS and observed expected certificate; remove → no active site and preserved backup per contract.
- Redacted logs must stay site-scoped. Block wrong-site or removed-site restore. Verify no stale route/hostname is unintentionally accepted for a new operation; coordinate P2 for daemon transitions. Pay attention to dependencies between operations, not just isolated success.
- **Exit:** give P6 exact ordered requests and assertions including persisted IDs, HTTP body, TLS serial, old/new states and retention. If a full runtime dependency is missing, identify the missing proof. No real public CA or DNS changes here.

## P4 · Identity and jobs without a second dispatcher

- Preserve local first-owner bootstrap, no default password, session rotation, logout, CSRF, API token scope/revocation and safe output. Browser and API invoke the current typed services.
- Preserve commit-before-notification semantics; failed post-commit notification recovers on startup with the same public job ID. Replay is idempotent only for the same actor and intent; conflict on reuse for a different intent. Duplicate delivery must not repeat host effects. Ambiguous executor results stay recoverable; terminal conflicts remain safe.
- **Exit:** package tests for these contracts and proposed real worker/container checks for P6. Mocks/fakes show control-plane behavior but do not prove host effects.

## P5 · Dedicated Ubuntu packaging

- Preserve immutable versioned releases, stable key/DB/runtime state, web-worker-executor identities, WAL/SHM access for the app group, and pre-daemon recovery. Keep no-clobber treatment of existing services and managed files.
- Document testable install, reinstall, upgrade, rollback and ownership/readiness checks. Explain when recovery requires a coherent snapshot rather than replacing a binary. Verify syntax, bundle contents and unit relationships; do not run commands on a shared host.
- **Exit:** artifact/bundle evidence and test or explicit blocker for each local lifecycle path. Installer behavior with systemd/reboot is P7 unless genuinely demonstrated in a suitable disposable systemd environment.

## P6 and P7 · Integration and release

Bring in small reviewed commits, merge in dependency order, rerun affected checks on the combined tree, then freeze an exact commit. Resolve blockers using the full local reproduction path. Follow [acceptance gates](02-acceptance.md) for UI, Docker, one-shot and live VPS boundaries. Any new business/runtime work waits for scope approval. No worker sends a live test request or marks all of #183 complete.
