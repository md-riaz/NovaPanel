# NovaPanel Next: Laravel Go clean start

**Status:** The runnable foundation and its verification commands are documented in the [Next app README](../../next/README.md). Implementation is tracked in [issue #183](https://github.com/md-riaz/NovaPanel/issues/183).

## Start here

1. Use the [parallel Starter implementation spec](spec/README.md) for phase assignments, ownership, acceptance and the Codex worker prompt. Read [Framework-first architecture and verification](architecture.md) for implementation boundaries.
2. Open [Laravel Go offline documentation](references/laravel-go/README.md). Build against a pinned tag, not the docs branch.
3. Read [panel case studies](case-studies/README.md) for design trade-offs, not for code or vendor dependencies.
4. Use the [NovaPanel dashboard prototype](../prototypes/novapanel-dashboard.html) as the visual baseline only. Treat the old panel code and API draft as optional research. Next has its own runtime and public contracts.

**Product:** a single owner-managed VPS, with roles and optional site-scoped access, not shared hosting or a reseller platform. Routine jobs should not need SSH: create a site, connect a domain, enable TLS, deploy, inspect logs, install an optional dependency and recover a failed operation. Replicate the ease of guided hosting UIs, not their layout or feature inventory.

**Stack:** official Laravel Go on a pinned release, Go server templates, locally built Tailwind, self-hosted HTMX for server interactions, and Alpine CSP for local-only state. No Inertia/React SPA or required Node process in production. API-first means first-class JSON contracts, not forcing HTML handlers to call localhost HTTP.

**Fresh means:** start a new app under `next/` with the official framework as its application foundation; don't wrap the old `panel-web`, transplant the verb registry, or make the legacy agent or its state a hard dependency. Bring over independently reviewed validation, renderer logic and tests where still useful. Use disposable data and a separate dev port until migration and rollback are explicitly designed. Secure host execution is a distinct boundary, not a reason to preserve the old transport.
