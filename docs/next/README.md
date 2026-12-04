# NovaPanel Next: Laravel Go clean start

**Status:** research and implementation handoff only. No new application, deployment, or migration is included in this commit. Track implementation in [issue #183](https://github.com/md-riaz/NovaPanel/issues/183). The legacy application remains runnable and its canonical specs still govern that application. Read the [legacy agent instructions](../../AGENTS.md) and [spec entry point](../spec/README.md) before reusing behavior; resolve discrepancies with the architecture owner rather than silently changing legacy contracts.

## Start here

1. Read [Framework-first architecture and verification](architecture.md).
2. Open [Laravel Go offline documentation](references/laravel-go/README.md). Build against a pinned tag, not the docs branch.
3. Read [panel case studies](case-studies/README.md) for design trade-offs, not for code or vendor dependencies.
4. Check the [existing public REST schema](../api/openapi.yaml), [browser acceptance baseline](../../internal/web/README.md) and [Phase 8 API handoff](../phase8-api-foundation-handoff.md).

**Product:** a single owner-managed VPS, with roles and optional site-scoped access, not shared hosting or a reseller platform. Routine jobs should not need SSH: create a site, connect a domain, enable TLS, deploy, inspect logs, install an optional dependency and recover a failed operation. Replicate the ease of guided hosting UIs, not their layout or feature inventory.

**Stack:** official Laravel Go on a pinned release, Go server templates, locally built Tailwind, self-hosted HTMX for server interactions, and Alpine CSP for local-only state. No Inertia/React SPA or required Node process in production. API-first means first-class JSON contracts, not forcing HTML handlers to call localhost HTTP.

**Fresh means:** start a new app under `next/` with the official framework as its application foundation; don't wrap the old `panel-web`, transplant the verb registry, or make the legacy agent or its state a hard dependency. Bring over independently reviewed validation, renderer logic and tests where still useful. Use disposable data and a separate dev port until migration and rollback are explicitly designed. Secure host execution is a distinct boundary, not a reason to preserve the old transport.
