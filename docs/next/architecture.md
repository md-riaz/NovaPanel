# Framework-first architecture and verification

## Do not rebuild the framework

One composition root registers first-party feature packages through the Laravel Go package facilities as supported by the pinned release. Suggested modules: Sites, Jobs, Runtime Catalog, Processes, Database Inventory, and Git Providers. A module owns routes, policies, views, jobs, events and migrations as needed; it may contribute a navigation entry. Shared libraries are domain-neutral. No dynamic code download or loading into the privileged process. Optional installable **services** are separate from built-in software **modules**.

Evaluate each relevant native facility against the pinned docs and release tests. Add a short reuse/defer/gap entry to the implementation PR for each row; a gap must name the missing guarantee and have a regression test. Do not activate unused facilities merely to satisfy a checklist.

| Area | Prefer from Laravel Go | NovaPanel still owns |
| --- | --- | --- |
| App and modules | Bootstrap, config, services, package registration, route groups | Explicit module ownership and capabilities; no second IoC container or router |
| HTTP | Route keys/binding, request access/validation, middleware, response/error helpers, rate limiting | Site-scoped input rules, endpoint semantics and OpenAPI compatibility |
| Identity | Web session, cookies, CSRF, authentication, authorization/policies; request guard for bearer routes | MFA/step-up policy, scoped and revocable token data, correct object ownership, audited access |
| UI | Views, templates, built asset helpers, server validation | HTMX fragment UX and accessible fallback forms, Alpine CSP for local UI, redaction and no history cache for sensitive HTML |
| Data | DB connection, query/model tools, DB transactions, schema and migrations | Schema invariants, external-resource ownership and secret handling. Evaluate SQLite for single-VPS baseline; no parallel authority |
| Background work | Typed queued jobs, events, scheduler, console, workflow primitives if warranted | Idempotency, durable dispatch/transaction boundary, host locks, replay/checkpoints, reconcile and rollback semantics |
| Integrations | HTTP client, middleware, events, config, fakes | GitHub App keys/installation scope, raw-body signature verification, dedupe, exact commit selection |
| Operations and tests | Logging/tracing, fakes, HTTP/queue/event/database tests where supported | Secret-safe audit, disposable VM integration, power-loss/cross-store verification and upgrade/rollback tests |

## Route versus operation versus host action

- **Route:** bind and validate HTTP input, authenticate, enforce policy, and map the result to JSON or an HTMX response. A route and its parameters replace the old transport-level verb registry and generic envelope. They do not inherently implement a job, authorize a resource, or safely manipulate the host.
- **Application operation:** e.g. `Sites.Create(ctx, actor, input)` and `Jobs.Get(ctx, actor, id)`. Name them in Go and inject them into route/CLI/integration handlers. Enforce permissions and invariants at the appropriate service boundary for non-HTTP callers too. Do not add a generic `Dispatch(name, args)` layer or use string verbs as an internal API.
- **Job and executor:** a typed job resumes work with stable resource identity; only a narrow typed host primitive can change OS state. Keep web and worker unprivileged. If OS privilege is required, design per-capability operations with caller checks, verified arguments and no arbitrary shell, rather than moving the old RPC daemon wholesale. The local mechanism is a design decision to validate separately, not a reason to expose another public API.

Browser routes use session and CSRF; REST uses scoped bearer credentials; provider webhooks use their own signature middleware. All invoke the same application services. Return stable job IDs and safe user-facing progress. Keep debug or executor output and secret values out of HTTP errors, public logs, browser history and audit metadata.

## Two release-specific integration checks

- **API prefix:** use `Routes.APIPrefix = "/v1"` and register relative resource paths with native API route registration; do not accidentally expose only `/api/v1`. If a browser integration actually needs cross-origin API calls, explicitly enumerate the permitted origins and paths separately. See [API routing](references/laravel-go/upstream/docs/routing.md#api-routes).
- **Durable admission:** in v0.2.0, [native queue dispatch inside a DB transaction](references/laravel-go/upstream/docs/queues.md#jobs-and-database-transactions) supplies an ID before the queue push, which runs after commit and can fail without rolling back admission. Commit a stable operation record and public idempotency mapping together; ensure it can become runnable after a restart even if the first push failed. A durable outbox/reconciler that dispatches a native typed job keyed by the public operation ID is one candidate; native facilities that prove the same guarantee are welcome. Test injected post-commit push failure, restart plus recovery, replay returning the original public ID, and duplicate queue delivery producing no duplicate host effect.

## Delivery order and gates

1. **Shell:** pin Go, Laravel Go, frontend dependencies and lockfiles. Create the first-party package registration and native routes. Build local assets; serve pages and health without Redis or Node at runtime. Test cookie/CSRF/rotation/logout and bearer policies. No production deploy.
2. **Sites + Jobs:** preserve the current [OpenAPI](../api/openapi.yaml) examples, validation, status/headers, pagination and token scopes; prove all seven operations against Next. Start with static/PHP creation and HTMX progress. Demonstrate replay of a duplicate create with unchanged input, a conflicting use of the same idempotency key, cancelled/failed work behavior as currently supported, and recovery after a worker restart. Verify that moving from database intent to enqueue cannot lose a committed operation; make the transaction or recovery strategy explicit.
3. **Host verification:** Ubuntu 24.04 disposable VM; Nginx owns public HTTP/S, default PHP-FPM via per-site socket, per-site non-root user. Verify consistent ownership and isolation, config validation before reload, recovery when interrupted, scoped credentials and redacted logs. For every cross-store resource, cover ownership, stable identity, crash/replay, update/rotate, deletion, and concurrency as in [legacy lifecycle guidance](../../AGENTS.md).
4. **Module independence:** Database Inventory registers its own routes, nav, permissions and view. No Sites/Jobs edits beyond explicit composition contracts. Add Processes with native systemd lifecycle, and a curated optional runtime/service catalog; health checks and supported version constraints precede activation.
5. **Integration:** GitHub App with repository/branch binding and opt-in automation. Verify signed raw request, deduplicate atomically, pin each signed commit and prove two rapid pushes plus one redelivery do not substitute or duplicate deployments. Never build or run untrusted workloads as the panel worker.
6. **Broaden workloads after parity:** private Apache/OpenLiteSpeed engines, WordPress and Laravel PHP recipes, then Node/Python/Go/Rust/native artifact and Docker/Compose deployment. Prove OLS HTTPS, real client IP, caching and purge behind Nginx before claiming LSCache. Prefer prebuilt artifacts where practical; do not install every toolchain. No cPanel/CloudLinux/shared-hosting parity target.
7. **Cutover:** separate reviewed data migration and rollback plan. Do not attach the fresh app to the existing SQLite database or assume a new Laravel job schema can interpret old state.

## Gate for code reuse

Read the existing Sites/Jobs tests and web checks, then classify each candidate: keep a pure domain helper/test, adapt a narrow capability, or replace framework plumbing. Preserve documented observable behavior; do not carry old design by default. Use characterization tests for rendering, idempotency, crash replay, isolation and audit before replacing those paths. No runtime or compatibility test has been run by this documentation change.
