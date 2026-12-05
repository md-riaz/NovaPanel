# Working on NovaPanel Next

This directory is the new Laravel Go single-VPS panel. The legacy panel and its specs describe a separate implementation; do not treat them as a public API, migration path, or design contract for Next.

1. Read [Next's parallel Starter spec](../docs/next/spec/README.md) and the [phase ownership table](../docs/next/spec/01-worker-phases.md). Use the exact base and exclusive file paths assigned by the lead.
2. Consult [Next architecture](../docs/next/architecture.md), [pinned framework docs](../docs/next/references/laravel-go/README.md), and [Next OpenAPI](openapi.yaml). Reuse the existing typed services, jobs, and privilege boundaries. For UI, use the linked NovaPanel prototype as a visual reference only.
3. Follow [local and release acceptance](../docs/next/spec/02-acceptance.md). Record what was actually tested in the [handoff format](../docs/next/spec/03-worker-handoff.md). Workers do not push release/acceptance tags or operate live systems.

The lead resolves shared-file ownership, sequencing, contract changes and any conflict with the phase spec. Do not replace current working behavior just to reimplement an already satisfied row.
