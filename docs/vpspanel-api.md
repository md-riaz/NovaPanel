# NovaPanel — API Design

How NovaPanel's API should work. Companion to `vpspanel-plan.md` (§2 architecture, §4 decisions, §8
Phase-8 API). Covers the **two planes** and keeps the single-VPS scope — there are no
tenant/account/package/reseller endpoints.

```
Plane 1 — Public HTTP/REST API   → what scripts and CI call (OpenAPI 3.1, token-scoped)
Plane 2 — Agent RPC              → typed verbs over the Unix socket; the ONLY path to the system
```

The public API is a **thin, authorized façade** over agent verbs. It never exposes a raw verb, never
takes a shell string, and each admitted slow mutation becomes a **job + audit event**. A public-API compromise
inherits only the scopes a token carries — and, underneath, only the fixed set of agent verbs.

---

## 1. Principles

- **Versioned, stable:** everything under `/v1`. Breaking changes → `/v2`; additive changes don't bump.
- **JSON only.** `Content-Type: application/json`; UTF-8; snake_case fields.
- **Async by default for real work.** Anything that touches the system returns **`202 Accepted` +
  a `job` reference**; the caller polls the job. Pure reads are synchronous.
- **Idempotent mutations.** Each authenticated `POST`/`PATCH`/`DELETE` requires an `Idempotency-Key` header; a repeat with
  the same key returns the original job, never a second one.
- **Least privilege.** A token carries explicit scopes. **No scope maps to a shell or a raw agent
  verb.** Sensitive actions (restore, firewall) are excluded from tokens unless an automation grant
  is attached (§4).
- **Every mutation is audited** (actor = token name or user), and leaves a job record.
- **Errors are typed.** A stable `code` string the caller branches on, plus a human message.
- **Single server.** Resources are this VPS's sites, databases, domains, backups — no `/accounts`,
  `/packages`, `/resellers`.

---

## 2. Authentication

The shipped `/v1` routes require `Authorization: Bearer <npat-token>`. The agent stores the
Argon2id hash, honors expiry and revocation, and makes each scope, MFA and ownership decision.
The web tier verifies with the peer-only `tokens.verify` to rate-limit by stable token ID.
The browser console continues to use its CSRF-protected session cookie on its own routes.

Every REST route declares bearer authentication. The default-deny router rejects unregistered
operations. The webhook contract in §7 is a future slice.

---

## 3. Conventions

**Base:** `https://<panel-host>:<port>/v1` (the panel's own TLS endpoint).

**Async job pattern.** Admitted slow mutations return 202 and a job poll link.
```http
POST /v1/sites
→ 202 Accepted
{ "job": { "id": "01ARZ3NDEKTSV4RRFFQ69G5FAV", "status": "queued", "verb": "site.create" },
  "links": { "job": "/v1/jobs/01ARZ3NDEKTSV4RRFFQ69G5FAV" } }
```

Job detail includes status, step, progress, events and any result. Status values are `queued`,
`running`, `succeeded` and `failed`. Job IDs are canonical ULIDs and event times are Unix
milliseconds. List jobs with `limit` (default 50, max 200) and optional `status`. Use the returned
`next` value as `before` to continue.

**Idempotency.** Authenticated POST, PATCH and DELETE requests require a UUID `Idempotency-Key`.
The agent returns the same job for the same principal, key and projected operation for 24 hours.
Reusing the key with a different operation or args returns 409. Retry with the same UUID after an
uncertain delivery.

---

## 4. Scopes

A token's power is the union of its scopes. Reads and writes are separate; destructive/host-risk
actions are gated harder.

| Scope | Grants |
|---|---|
| `system:read` | server status, services, metrics, job status |
| `sites:read` | list/read sites, domains, PHP, logs metadata |
| `sites:write` | create/update/delete sites, domains, SSL issue/renew |
| `deploy` | trigger deployments, read deployment history |
| `databases:read` / `databases:write` | DB + user list / create, rotate, delete |
| `dns:write` | create/update/delete DNS records (via provider) |
| `backups:read` / `backups:write` | list/create snapshots |

**Excluded from ordinary tokens** (need a separately provisioned **automation grant**, because they
can lock out or destroy and a token cannot present MFA):
```
backups:restore      firewall:write      ssh:write      tokens:write      system:power (reboot)
```
MFA verbs with a registered token scope are available to a stepped-up user or a token explicitly marked
`automation=true` whose creation required a step-up. Token management stays session-only. No scope ever grants "run a command."

---

## 5. Resources (REST surface)

Representative endpoints — all under `/v1`, all mapping to agent verbs (§6). `(async)` = returns a job.

The [OpenAPI file](api/openapi.yaml) lists the shipped routes in full. The rest of this section
describes later slices.

| Method | Path | Agent verb |
|---|---|---|
| GET | `/jobs` | `job.list` |
| GET | `/jobs/{id}` | `job.status` |
| GET | `/sites` | `site.list` |
| GET | `/sites/{id}` | `site.get` |
| POST | `/sites` | `site.create` |
| PATCH | `/sites/{id}` | `site.update` |
| DELETE | `/sites/{id}` | `site.delete` |

Create takes `type` (`static` or `php`), `primary_domain`, optional `name` and, for PHP,
optional `php_version`. PATCH takes the 03 site fields, with an owner-only HSTS check in the
agent. A PHP-version-only update delegates to a `php.set` job. DELETE takes optional,
independent `purge_files` and `purge_databases` flags and requires an automation grant.

System, job cancellation, WordPress and claim handling, site logs, SSL and PHP subresources
are deferred, as are the following resources.

**Deployments** (Git)
```
GET    /sites/{id}/deployments           history (commit sha, status, when)
POST   /sites/{id}/deployments   (async) deploy a ref → deploy.run  (body: {ref|commit})
GET    /deployments/{id}                 one deployment (job + logs + pinned sha)
```

**Databases**
```
GET    /databases                        list
POST   /databases               (async)  create db + least-priv user → database.create
POST   /databases/{id}/rotate   (async)  rotate user password → database.rotate_password
DELETE /databases/{id}          (async)  delete → database.delete
```

**Domains & DNS** (external provider, Cloudflare first)
```
GET    /domains
GET    /domains/{id}/dns                  records
POST   /domains/{id}/dns         (async)  create record → dns.record.create
PATCH  /domains/{id}/dns/{rid}   (async)  update → dns.record.update
DELETE /domains/{id}/dns/{rid}   (async)  delete → dns.record.delete
```
MX/SPF/DKIM/DMARC are never proxied through Cloudflare (enforced server-side, not a client choice).

**Backups**
```
GET    /backups                           snapshots
POST   /backups                 (async)   create snapshot → backup.create
POST   /backups/{id}/restore    (async)   restore (scope backups:restore + confirm token) → backup.restore
```
Restore requires a typed confirmation body (`{ "confirm": "<site-or-db-name>" }`) and takes a
pre-restore safety snapshot — the API mirrors the UI's safe-by-default rule.

**Security** (host-risk — automation grant only)
```
GET    /firewall                          current UFW rules
POST   /firewall                (async)   apply preset → firewall.apply  (dry-run + auto-revert; SSH kept)
GET    /ssh/keys                          authorized public keys
POST   /ssh/keys                (async)   add public key → sshkey.install   (public keys only)
```

There is intentionally **no** `/exec`, `/run`, `/command`, or raw-config endpoint.

---

## 6. Plane 2 — Agent RPC (internal)

The public API handlers talk to the root agent over the Unix socket; this is the only path to the
system. Verified against BHPanel's real `Daemon.php` pattern.

**Transport:** newline-delimited JSON over `unix:///run/novapanel/agent.sock` (`0660 root:novapanel`).

**Request / response**
```json
// request
{ "id":"req_…", "verb":"site.create", "args":{…}, "actor":"token:ci-deploy",
  "session":"<hex>", "deadline":"2026-…Z" }
// response
{ "ok":true, "data":{…}, "error":"", "code":"" }      // code is a STABLE string on failure
```

**Rules**
- `args` is JSON, **never interpolated**; the agent executes **argv arrays, never `sh -c`**.
- Authorization is **in the agent** (session → role check), not the web tier.
- `internal/rpc/messages.go` is the **single canonical registry**; an architecture test fails the
  build if any agent handler is reachable without a registered verb.

**Verb namespaces (single-VPS set):**
```
site.*  ssl.*  php.*  database.*  dns.*  backup.*  cron.*  files.*
firewall.*  sshkey.*  service.*  system.*  deploy.*  module.*  job.*  audit.*  session.*
```
**Forbidden permanently:** `shell.execute`, `run-command`, exec-arbitrary-string,
write-arbitrary-root-path. (Dropped from BHPanel's set: all tenancy verbs — `account.*`, `package.*`,
`reseller.*`, `collab.*`, `dnscluster.*`, `import.*`, billing.)

---

## 7. Webhooks

**Inbound deploy webhook** (Decision D1 — HMAC-SHA256, verified in the agent):
```
POST /v1/webhooks/deploy/{hook_id}     (unauthenticated route — authenticated by signature)
Headers: X-Hub-Signature-256: sha256=<hmac of raw body>,  X-Delivery-Timestamp: <unix>
```
- The route is **thin**: it forwards the **raw body + signature** to the agent's `deploy.hook` verb.
  The secret lives root-only behind the agent; the internet-facing route holds nothing.
- **Uniform refusal:** any failure (bad signature, unknown hook, stale timestamp) → one response
  (`202 "not accepted"`) so a prober can't enumerate which hook IDs exist.
- Body size-capped; timestamp+nonce replay window; POST-only; routed **before** CSRF and the sign-in
  gate (no session to spend).

**Outbound event webhooks** (later): the panel POSTs signed events (`job.succeeded`, `cert.renewed`,
`backup.failed`) to a user URL, with the same HMAC scheme — so NovaPanel is a good webhook citizen in
both directions.

---

## 8. Errors, status codes, limits

Errors use a stable F3 code and sanitized message.
```json
{ "error": { "code": "bad_request", "message": "Bad Request",
             "details": { "reason": "invalid_request" } } }
```

| Status | Code |
|---|---|
| 400 | `bad_request` or `invalid_argument` |
| 401 | `unauthenticated` |
| 403 | `forbidden` |
| 404 | `not_found` or `unknown_verb` |
| 409 | `conflict` or `interrupted` |
| 412 | `precondition_failed` |
| 423 | `locked` |
| 429 | `rate_limited` with `Retry-After` |
| 500 | `agent_error` |
| 501 | `unsupported` |
| 503 | `agent_unavailable` |
| 504 | `deadline_exceeded` |

F16's token bucket is keyed by verified token ID. A shared pre-authentication rate and concurrency
budget bounds verification work. See the [#66 ruling](phase8-api-foundation-handoff.md#66-bearer-rest-core-ruling)
for the budgets.

---

## 9. OpenAPI & docs

The server loads and validates the hand-maintained [OpenAPI 3.1 document](api/openapi.yaml) at
startup and validates requests against it. The document describes the agent scope per route.

Create a static site from CI and poll the job URL returned under `links.job`.

```bash
curl --fail-with-body -X POST https://panel.example:8443/v1/sites \
  -H "Authorization: Bearer $NOVAPANEL_TOKEN" \
  -H 'Idempotency-Key: 962775f0-35aa-4770-8ac3-f0760dfd5105' \
  -H 'Content-Type: application/json' \
  -d '{"type":"static","primary_domain":"store.example.com"}'
```

---

## 10. What stays out of the API (by design)

- No raw command / config endpoint, ever.
- No tenant/account/package/reseller/billing endpoints (single-VPS product).
- No scope that grants shell or an unlisted agent verb.
- No endpoint returns a secret twice (tokens, DB/user passwords, private keys are show-once).
- Restore, firewall, SSH-key, reboot, and token-minting are **not** reachable by an ordinary token —
  they need a user+MFA or an explicit automation grant.
