# Phase 8 API foundation and rulings for #66

The verifier foundation started at main `11bb4e5012562c9f6372b18cc4bf17e4b24dc090` (Phase 7 DNS-01 code, fixtures and real Pebble acceptance). The REST core starts from merged #181 at `3124571c18150ca3099d62c5510b83a581eb6603`. Public external staging remains open in #65 for release acceptance.

## What main already provides

- Migration [0004](../internal/store/migrations/0004_api_tokens.sql) creates both `api_tokens` and `idempotency`. [Phase 2 token verbs](../internal/verbs/tokens.go) already create/list/revoke tokens. Creation requires an admin user session with fresh MFA even for ordinary tokens, and the Argon2id PHC of the secret is the only stored credential material. F11 protects the synchronous show-once reply after a committed create. There is no token-management web UI on main. `tokens:write` is accepted for automation grants, but the canonical scope column for every token-management verb is blank. Keep the session-only management policy and remove any promise that a token can mint or manage tokens unless the head explicitly changes 01.
- [The stored resolver](../internal/rpc/session_store.go) splits the bearer, looks up its stable token ULID, verifies Argon2id, and rechecks revocation, expiry, creator status and expected PHC while recording `last_used`. [The dispatcher](../internal/rpc/messages.go) uses scopes in place of a user role for tokens and requires automation as well for MFA verbs. F4 also grants job owners direct access to their own `job.status` and `job.claim`, regardless of token scopes. The Phase 8 foundation adds only the 01/03 `tokens.verify` plumbing, with the same resolver and a web-UID peer check. A future limiter can use its verified token ULID. The original bearer still goes in the actual RPC's `session` for fresh agent authentication and authorization, including revocations between RPCs.
- F4/F6 async idempotency is live. [Dispatch](../internal/rpc/messages.go) forwards a key on slow verbs, hashes the verb and serialized RPC args, and serializes lookup through admission. [The queue](../internal/jobs/queue.go) keys by authenticated session/token identity and the supplied key, using a NUL separator. [The store](../internal/store/job_idempotency.go) atomically records jobs, any claims, and replay mapping, with a 24-hour expiry. Same payload replays the original job, and a mismatch returns F3 `conflict` (409). F19 bounds claim replay. [02](spec/02-data-model.md#phase-2--api-tokens) and migration comments describe colon-separated token IDs and HTTP method/path/body payload hashes. No such HTTP digest reaches the current F2 request. The synchronous result-replay contract in F4 and 02 is also unwired. Amend the prose to the trusted-principal and canonical RPC operation/payload semantics, preserving existing rows and clients. If byte-level HTTP identity is intended, rule the transport field, framing and compatibility explicitly.

## Fixed route matrix

Paths below are relative to `/v1`. Every path and method comes from [API design §5 or §7](vpspanel-api.md#5-resources-rest-surface). Scope and MFA are agent registry attributes from [01](spec/01-rpc-and-verbs.md). Shapes come from [03](spec/03-verb-shapes.md). A registered target with an unresolved input or projection is listed so the head can resolve the exact mapping. The routes are proposals for the HTTP contract.

| Method | Path | Registered RPC | Scope and mode | Contract disposition |
|---|---|---|---|---|
| GET | `/system` | None | — | Canonical `system.status` and `system.metrics` are both absent from the built registry. The promised aggregate spans their two shapes. Defer the route or implement and choose one canonical projection. |
| GET | `/jobs` | `job.list` | `system:read`, sync | Bind `status` to RPC `state`. Use the existing `limit/before` cursor. |
| GET | `/jobs/{id}` | `job.status` | `system:read` or job owner, sync | Bind `id`. Specify one status mapping and event/result projection. |
| POST | `/jobs/{id}/cancel` | None | Canonical `job.cancel` is `system:write`, sync | No implementation. Defer or rule queued/running/terminal transitions, ownership and retry semantics. Existing job schema has no cancelled state. |
| GET | `/sites` | `site.list` | `sites:read`, sync | Existing site projection. |
| POST | `/sites` | `site.create` | `sites:write`, async | Use 03's `primary_domain`, `php_version` and typed WordPress input. Resolve required WordPress claim transport. |
| GET | `/sites/{id}` | `site.get` | `sites:read`, sync | Bind `site_id`. |
| PATCH | `/sites/{id}` | `site.update` | `sites:write`, async | Bind `site_id`. Redirect CRUD uses other existing verbs, so omit redirects from this body. Require idempotency on this PATCH. |
| DELETE | `/sites/{id}` | `site.delete` | `sites:write` + MFA, async | Bind `site_id`; document both independent purge flags. Token callers need automation. |
| GET | `/sites/{id}/logs` | `log.tail` | `sites:read`, sync, admin for browser sessions | Bind `site_id` and `tail` → `lines`. The only existing site-local target is PHP errors, so rule that projection or defer. `stream=access` is unsupported. |
| POST | `/sites/{id}/ssl` | `ssl.issue` or `ssl.renew` | `sites:write`, async | §5 offers both on one path. Fix this path to issue for v1 or define a typed action discriminator with two static bindings. |
| POST | `/sites/{id}/php` | `php.set` | `sites:write`, async | Bind `site_id`, take version and optional limits. |
| GET | `/sites/{id}/deployments` | `deploy.history` | `deploy`, sync | Bind `site_id`, use the existing limit. |
| POST | `/sites/{id}/deployments` | `deploy.run` | `deploy`, async | Bind `site_id`, accept canonical `ref`. A SHA-shaped ref is not an exact pinned-commit contract. |
| GET | `/deployments/{id}` | None | — | `deploy.status` takes a site ID and returns the current deployment summary. Use the existing job poll for a job ID and defer this resource lookup. |
| GET | `/databases` | `database.list` | `databases:read`, sync | Existing database projection. |
| POST | `/databases` | `database.create` | `databases:write`, async | Use canonical input, including 03's database naming amendment. Password uses F19. |
| POST | `/databases/{id}/rotate` | `database.rotate_password` | `databases:write` + MFA, async | Bind `db_id`; only the primary user rotates. Token callers need automation. Password uses F19. |
| DELETE | `/databases/{id}` | `database.delete` | `databases:write` + MFA, async | Bind `db_id`. Token callers need automation. |
| GET | `/domains` | None | — | `site.get` lists domains for one site. Defer the global list or specify and implement a projection in the agent. |
| GET | `/domains/{id}/dns` | `dns.record.list` | `dns:read`, sync | Specify the path identifier. Existing input is configured zone name, and the list is of managed records. |
| POST | `/domains/{id}/dns` | `dns.record.create` | `dns:write`, async | Bind configured zone name. |
| PATCH | `/domains/{id}/dns/{rid}` | `dns.record.update` | `dns:write`, async | Bind zone name and managed record ULID. Require idempotency on this PATCH. |
| DELETE | `/domains/{id}/dns/{rid}` | `dns.record.delete` | `dns:write`, async | Bind zone name and managed record ULID. |
| GET | `/backups` | `backup.list` | `backups:read`, sync | Existing optional `repo_id` and `target_ref` filters. |
| POST | `/backups` | `backup.create` | `backups:write`, async | Require typed target and repo ID. Repository discovery is outside §5. |
| POST | `/backups/{id}/restore` | `backup.restore` | `backups:restore` + MFA, async | Bind `backup_id` and canonical target-name confirmation and scope. |
| GET | `/firewall` | `firewall.status` | `system:read`, sync | The §5 automation-only subheading conflicts with the read scope. |
| POST | `/firewall` | `firewall.apply` | `firewall:write` + MFA, async | Accept structured rules. To ship a usable API workflow, also rule fixed confirm/revert paths for the registered synchronous verbs, or defer apply. |
| GET | `/ssh/keys` | `sshkey.list` | `sites:read`, sync | Require a site ID query parameter. The §5 automation-only subheading conflicts with the read scope. |
| POST | `/ssh/keys` | `sshkey.add` | `ssh:write` + MFA, sync | §5 names nonexistent `sshkey.install` and promises async. Use the canonical synchronous result with agent idempotency or defer this route. |
| POST | `/webhooks/deploy/{hook_id}` | None yet | HMAC, uniform 202 | Canonical internal `deploy.hook` is absent. It is the fixed adapter for this path. Its job is the registered `deploy.run`. |

`tokens.verify` and `deploy.hook_create/list/delete` have zero direct public routes. No Phase 8 route accepts an arbitrary verb, command, execution path or scope. Scope descriptions may be generated or checked against 01 for documentation. A handler forwards the credential and relies on the RPC verdict.

## Rulings to close before building the adapters

The proposals in this section predate the #66 ruling below. They remain background for later slices.

### REST execution and representation

1. **Contradiction in execution class.** Phase 8 deliverables 4–5 and API design §1/§5 promise jobs for every mutation. Canonical 01 limits this to slow verbs and 03 already defines synchronous shapes including `sshkey.add` and `job.cancel`. Pin 202 + job for slow verbs and 200 + typed result for ordinary synchronous mutations. Keep the webhook's fixed 202 as its own case. Prefer deferring all synchronous writes except those needed for the firewall deadman until a concrete atomic result/replay contract is written. If shipping a sync write, persist the sanitized committed result and key in the same agent transaction as the mutation where possible. Existing multi-store mutations need a per-operation ruling. Keep show-once token and hook creation out of generic result caching.
2. **Contradiction and missing idempotency policy.** Phase 8 says POST/DELETE with a token-only key. API design §§2–3 allows browser sessions and expects all mutations to accept a key, including two PATCHes. Require one UUID for each authenticated POST/PATCH/DELETE, bind it to the current resolved session or token, and document that a rotated browser session starts a new namespace. Exempt the HMAC webhook, which has its own replay mechanism. Prefer the existing verb + stable projected RPC args hash and the established 24-hour agent behavior. Define `job.claim` as a one-shot exception if exposed by POST.
3. **Missing routes and shapes.** Approve the subset and disputed inputs in the matrix. Give `/jobs/{id}` explicit ULID/state projections, with DB `done` rendered as API `succeeded`. Use existing cursors where available and bounded lists elsewhere, since §3's page/total envelope is absent from 03. Remove `links.events` or define the missing events route. F4/F19 already authorize a claim for its owner, but §5 gives no HTTP path and the Phase 8 202 example drops the claim token. Approve a fixed owner-bound `POST /jobs/{id}/claim` mapped to `job.claim`, expose the admission claim only under no-store and preserve all F19 replay and consumption rules, or defer WordPress and DB secret-minting endpoints.
4. **Contradictions at the edge.** Use F3 codes and status mappings, replacing §8's unsupported 422/custom code examples. Adopt Phase 7's registered `dns:read` and `dns:write`, and choose how the agent distinguishes no integration (Phase 8 wants `unsupported`) from an unknown zone (current [DNS lookup](../internal/verbs/dns.go) returns `not_found` for both). Use a configured zone name directly in the DNS path if approved. Enforce CSRF for cookie mutations along the existing F4 path. Clarify which credential wins if both cookie and bearer appear. Rate-limit by verified stable bearer ID or resolved session ID using F16's existing rate configuration. Rule a bounded pre-authentication budget for repeated failed verifications and webhook validation, since a post-verification bucket alone cannot bound Argon2id work. Keep the latter's uniform response when throttled.

### Webhook authority and lifecycle

1. **Missing service identity.** 01's internal section and Phase 8's OWED block give the web peer access to the verifier only. They do not authorize that peer to submit a job as an admin. Grant an agent-constructed webhook service principal, with stable `hook_id` and site binding, after verification. Persist it for F11 audit and F6 restart authorization. Limit it to `deploy.run` with `deploy` authority, no automation/MFA, no wildcard and no PAT or browser identity. Pick the exact durable principal/role representation and worker check in one ruling. [Current worker authorization](../internal/rpc/jobs.go) only understands user roles and token-shaped scope snapshots. Do not accept an actor or authority marker from the request.
2. **Missing lifecycle contract.** Treat the hook row and `webhook:<hook_id>` sealed secret in 02 as a single SQLite-owned object. Create row plus sealed secret atomically after validating active configured site and permitted branch. List only explicit metadata. Pin the F11 committed-show-once reply rule for create; replay must never reveal the old secret. Defer rotation as delete and recreate with a new ID and secret. Delete by hook ID in the same transaction as sealed secret and delivery cleanup, including explicit site-delete cleanup because the hook-row cascade does not cover the separate secrets table. Rule already-deleted behavior and permit new IDs for reused branch names. Serialize hook admission and delete under a consistent site→hook lock order. Recheck bindings under lock. Rule that previously accepted jobs can finish subject to the normal active-site execution checks, while later deliveries cannot enqueue.
3. **Contradictory wire description and missing admission details.** Prefer Phase 8's folded-in timestamp-dot-raw-body HMAC, 5-minute window, dummy HMAC for unknown IDs, F16 cap, and identical 202 accepted outcome, plus canonical 03 `body_b64`. Sync API design §7 and decide exact response bytes/content type. Rule the provider event/schema, branch ref comparison, repository binding and full SHA validation. `deploy.run` currently takes a ref and resolves it at execution. Rule an immutable verified/pinned SHA path through the same executor and whether the SHA must belong to the configured branch. Do not turn an admitted push into deployment of a later branch tip. Atomically commit the delivery seen marker with F6 job admission so retry after a crash cannot lose a valid delivery or start a second job. Use one canonical decoded signature representation and define pruning against the entire acceptance interval, including future clock skew if allowed.

### OpenAPI 3.1

Approve a pinned validator after a compatibility test against the actual schema dialect. Phase 8's External refs leaves the choice open. Keep one hand-maintained local OpenAPI file, load and validate it at startup, and have CI compare its method/path/operation set with the explicit route table. Include schema tests for bodies, path and query parameters, header requirements and typed invalid-request errors. Limit schema validation to the fixed HTTP surface, leaving typed RPC validation authoritative. Webhook transport and schema failures must use the same uniform response as agent refusals. The raw bytes must survive any schema validation unchanged.

## #66 bearer REST core ruling

| Route | Fixed RPC | Agent authority |
|---|---|---|
| `GET /v1/jobs` | `job.list` | `system:read` |
| `GET /v1/jobs/{id}` | `job.status` | `system:read` or job owner (F4) |
| `GET /v1/sites` | `site.list` | `sites:read` |
| `GET /v1/sites/{id}` | `site.get` | `sites:read` |
| `POST /v1/sites` | `site.create` | `sites:write` |
| `PATCH /v1/sites/{id}` | `site.update` | `sites:write`; existing owner check for HSTS |
| `DELETE /v1/sites/{id}` | `site.delete` | `sites:write` plus automation for the MFA gate |

- Every binding declares bearer auth explicitly. Cookies are ignored. Unknown methods and paths
  receive typed `not_found` without reaching RPC. A syntactically valid PAT enters a global
  pre-verification bucket with four times the F16 rate and burst, and at most four verifications
  in flight. Successful verification uses the stable token ULID for the per-token F16 bucket with
  a 4,096-entry cap and reclaim of fully refilled buckets. Both limits use elapsed time and return
  `rate_limited` with `Retry-After: 1`. No client-supplied token ID or forwarded address selects a
  bucket. The original bearer goes back as `session` for each resource RPC. The web process keeps
  no bearer or authorization verdict between requests.
- Write schemas use the 03 field names. Create accepts static and PHP types. Path IDs bind
  `site_id` or `id` as appropriate. PATCH and DELETE accept a matching `site_id` in the body and
  reject a mismatch. DELETE defaults both purge flags to false. The adapter uses only
  `site.update` for PATCH; PHP-version-only requests may return the canonical delegated `php.set`
  job. Mismatched inputs, unknown fields, duplicate object keys, repeated query parameters and
  malformed UUID headers receive typed `bad_request`.
- F4 and 02 describe the existing agent replay namespace, payload digest, 24-hour TTL and conflict.
  The web tier lowercases UUID text, projects a JSON object with stable field ordering, and
  normalizes explicit false DELETE defaults to omission. Only an admitted slow-job reply or its
  replay produces 202. Only the job poll link is sent. The generic F19 reservation data returned
  by the existing queue is discarded at the HTTP boundary. WordPress and other secret-bearing
  creation wait for the no-store claim contract.
- Job lists use the bounded F6 `limit/before` cursor (default 50, maximum 200). The HTTP
  `status=succeeded` filter selects agent `state=done`. Job output maps `done` to `succeeded`
  and exposes `queued`, `running` and `failed` directly. Lists return job summaries and an
  optional `next`. Detail adds step, progress, events and optional public result/error code.
  F3 governs refusals. Socket and transport errors return sanitized `503 agent_unavailable`.
- No new lifecycle authority is introduced. Ownership and durable site identity stay in the agent.
  F6/F7 govern replay and ensure-state, and the Phase 3/4 site rules retain execution-time locks,
  validated updates and identity-bound deletion with the two independent purge flags. Create
  mints no public secret in this slice. No store, job, lock, or verb attribute changes in 01 or
  03 are needed. The 02 SQL comments and F4 prose now reflect the existing slow-job replay code.

The compatibility probe exercised `kin-openapi v0.153.0` with a nullable type union, numeric
`exclusiveMinimum`, `const` and `unevaluatedProperties` through the 3.1 request validator before
pinning it. The embedded [OpenAPI document](api/openapi.yaml) validates at startup.
`go test ./internal/web -run TestREST` checks route/schema parity, missing auth markers, fixed RPC
targets, typed validation, cookie rejection, stable verified-ID buckets, the pre-authentication
budget, sanitized dial and RPC failures, and the real agent's scope, MFA, owner polling,
revocation between RPCs, replay and 409 paths. The Linux Go gates run on the draft PR.

Job cancel, cookie auth, synchronous mutations, public claim handling, WordPress creation,
other resources and webhook delivery remain subsequent slices.
