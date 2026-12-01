# 01 — RPC verb registry (v1 canonical set)

The authoritative list of every v1 verb and its `Verb` attributes (F13). A verb's phase spec **must
match this table**; the Registry is the single source of truth and the arch test enforces it. Shapes
(args/reply) are defined in each phase; this file fixes **name, who may call, and execution class**.

**Naming reconciliations (decided — resolves the review's db.*/deploy.* ambiguity):**
- Database verbs are **`database.*`** and **`dbuser.*`** (not `db.*`). DNS record verbs are
  **`dns.record.*`**. The Git deploy executor is **`deploy.run`** (the earlier `deploy.pull` name is
  dropped; manual deploys and the webhook both enqueue `deploy.run`).
- "All verbs are jobs" is **wrong**: only verbs with `Slow=true` enqueue. Reads (`*.list/get/status`,
  `files.read`, `log.tail`) are synchronous.

**Column key:** Pub=callable with an anon/no session · Role=min user role (O/A/RO) · R/O=`read_only`
may call it too · Scope=API-token scope (— = not token-reachable) · Slow · Eff=effectful (F6) · MFA.
`ObjectKey` given where Slow.

**Semantics (per F13), resolving the review's Role-vs-R/O confusion:** `Role` is the floor for a
privileged user; **`R/O ✓` additionally admits a `read_only` user** to that (read-only) verb even
though its `Role` is higher — so `firewall.status` (Role A, R/O ✓) is callable by an admin, an owner,
**and** a read-only user, but not by a token lacking `system:read`. A `kind=token` session is gated by
`Scope` alone, never by `Role`. `anon` may call only `Pub ✓` verbs.

| Verb | Pub | Role | R/O | Scope | Slow | Eff | MFA | ObjectKey / note |
|---|---|---|---|---|---|---|---|---|
| `ping` | ✓ | — | ✓ | — | | | | returns version |
| `agent.info` | | O | ✓ | — | | | | build/version/uptime |
| `session.login` | ✓ | — | | — | | | | rotates anon→user |
| `session.start` | ✓ | — | | — | | | | **idempotent get-or-create** anon session + csrf (pre-login bootstrap): live anon presented → returns it unchanged; none → mints (rate-limited per peer; exhausted → `rate_limited`); authed → `precondition_failed` (F3). Serves the anon pre-login CSRF re-fetch (F4) |
| `session.reauth` | | RO | | — | | | | **self-service**; sets mfa_at; rotates id + csrf |
| `session.logout` | | RO | | — | | | | **self-service** |
| `session.whoami` | | RO | ✓ | — | | | | returns role+csrf_token |
| `mfa.enroll` / `mfa.confirm` | | RO | | — | | | | **self-service**; returns otpauth URI once |
| `mfa.disable` | | RO | | — | | | ✓ | **self-service** |
| `tokens.create` | | A | | — | | | ✓ | automation grant needs step-up |
| `tokens.list` / `tokens.revoke` | | A | list:✓ | — | | | | |
| `system.status` / `system.metrics` | | RO | ✓ | system:read | | | | cpu/mem/disk/uptime |
| `service.status` | | RO | ✓ | system:read | | | | systemctl is-active |
| `service.restart` | | A | | system:write | ✓ | ✓ | | `service:<unit>` |
| `site.list` / `site.get` | | RO | ✓ | sites:read | | | | |
| `site.create` | | A | | sites:write | ✓ | | | `site:<name>`+`osuser:<username>` (F20.7 order; per-site OS user) |
| `site.update` | | A | | sites:write | ✓ | | | `site:<site_id>` |
| `site.delete` | | A | | sites:write | ✓ | | ✓ | `site:<name>`+`osuser:<username>` (ensure-absent; F20.7 order); refuses `precondition_failed` while a database is attached unless `purge_databases=true`; explicit purge removes attached databases and managed users, while `purge_files` controls user/home/docroot |
| `domain.add` / `domain.remove` | | A | | sites:write | ✓ | | | `site:<site_id>` |
| `ssl.issue` / `ssl.renew` | | A | | sites:write | ✓ | ✓ | | `site:<site_id>` (ACME, rate-limited) |
| `ssl.upload` | | A | | sites:write | ✓ | | ✓ | `site:<site_id>` — install a user-supplied cert+key (manual) |
| `ssl.auto_set` | | A | | sites:write | | | | `site:<site_id>` — turn Let's Encrypt auto-renew on/off |
| `ssl.status` | | RO | ✓ | sites:read | | | | |
| `php.set` | | A | | sites:write | ✓ | | | `site:<site_id>` |
| `php.list` | | RO | ✓ | sites:read | | | | |
| `redirect.add` / `redirect.remove` | | A | | sites:write | ✓ | | | `site:<site_id>` |
| `database.create` | | A | | databases:write | ✓ | | | `site:<site_id>`(if bound)+`db:<db_id>`+`dbuser:<username>` (F20.7; show-once pw via claim) |
| `database.rotate_password` | | A | | databases:write | ✓ | | ✓ | `site:<site_id>`(if bound)+`db:<db_id>`+`dbuser:<username>` (owner acct; F20.7 grandparent order, serializes against `site.delete`) |
| `database.delete` | | A | | databases:write | ✓ | | ✓ | `site:<site_id>`(if bound)+`db:<db_id>` (cascades users; F20.5 obj_id-matched) |
| `database.list` | | RO | ✓ | databases:read | | | | |
| `dbuser.create` / `dbuser.delete` | | A | | databases:write | ✓ | | | `db:<db_id>`+`dbuser:<username>` (F20.7) |
| `dbuser.list` | | RO | ✓ | databases:read | | | | lists secondary usernames for a `db_id` (non-secret identity; no password) |
| `files.list` / `files.read` | | A | | sites:read | | | | rooted at docroot, not home (B-D10) |
| `files.write`/`mkdir`/`move`/`delete`/`chmod` | | A | | sites:write | | | | runs as site user |
| `files.upload`/`archive`/`extract` | | A | | sites:write | ✓ | | | `site:<site_id>` (chunked/large) |
| `deploy.configure` | | A | | deploy | | | | per-site deploy key |
| `deploy.run` | | A | | deploy | ✓ | | | `site:<site_id>` (pinned SHA) |
| `deploy.rollback` | | A | | deploy | ✓ | | | `site:<site_id>` |
| `deploy.status` / `deploy.history` | | RO | ✓ | deploy | | | | |
| `cron.create`/`delete`/`enable`/`disable` | | A | | sites:write | ✓ | | | `site:<site_id>` |
| `cron.list` | | RO | ✓ | sites:read | | | | |
| `log.tail` | | A | | sites:read | | | | allowlisted targets only |
| `sshkey.add` / `sshkey.remove` | | A | | ssh:write | | | ✓ | public keys only |
| `sshkey.sftp_only` | | A | | ssh:write | ✓ | | ✓ | sshd render+reload |
| `sshkey.list` | | RO | ✓ | sites:read | | | | |
| `backup.create` | | A | | backups:write | ✓ | ✓ | | `repo:<repo_id>` |
| `backup.list` | | RO | ✓ | backups:read | | | | |
| `backup.verify` | | A | | backups:read | ✓ | | | `repo:<repo_id>` |
| `backup.restore` | | A | | **backups:restore** | ✓ | ✓ | ✓ | `site:<site_id>` or `db:<db_id>` per target, resolved from `backups.target_ref` before enqueue (excluded scope); execution then locks `repo:<repo_id>` second through terminal publication |
| `firewall.status` | | A | ✓ | system:read | | | | |
| `firewall.apply` | | A | | **firewall:write** | ✓ | ✓ | ✓ | `firewall` (excluded scope, armed revert) |
| `firewall.confirm` / `firewall.revert` | | A | | firewall:write | | | ✓ | cancels/fires the deadman (automation can confirm) |
| `dns.record.create`/`update`/`delete` | | A | | dns:write | ✓ | ✓ | | `zone:<zone>` |
| `dns.record.list` | | RO | ✓ | dns:read | | | | |
| `dns.verify` | | A | | dns:read | | | | resolver + provider check |
| `dns.purge` | | A | | dns:write | ✓ | | | `zone:<zone>` |
| `integration.set` | | A | | — | | | ✓ | probes all existing plus requested zones; existing provider zone identities cannot rebind; stores sealed provider token only after complete stable coverage |
| `integration.delete` | | A | | — | | | ✓ | synchronous/local-only; under integration→zone locks requires **every** managed DNS row gone, then atomically removes the stable-ULID integration, zone bindings, and sealed token; otherwise `precondition_failed` with all state retained |
| `integration.rotate` | | A | | — | | | ✓ | stable integration ULID; under integration→zone locks requires complete probes matching every stored provider zone identity, then atomically replaces the sealed token |
| `job.status` / `job.list` | | RO | ✓ | system:read | | | | |
| `job.claim` | | RO | | — | | | | one-shot secret (F6) |
| `job.cancel` | | A | | system:write | | | | |
| `reconcile` | | O | | — | ✓ | ✓ | | `system` (+ per-candidate `site:`/`osuser:`/`db:`/`dbuser:` acquired at execution, fixed order) |
| `update.check` | | A | ✓ | system:read | | | | |
| `update.apply` | | O | | — | ✓ | ✓ | ✓ | `system` (D2 signed) |
| `panel.backup_config` | | O | | — | ✓ | ✓ | | primary `panel`, then `repo:<repo_id>`; self-backup (B-D11/B20) |
| `module.install`/`enable`/`disable` | | O | | — | ✓ | | ✓ | `module:<name>` |
| `module.status` / `module.list` | | RO | ✓ | system:read | | | | |
| `audit.tail` | | A | ✓ | system:read | | | | |

**Additional verbs (pass-2 — were missing rows):**

| Verb | Pub | Role | R/O | Scope | Slow | Eff | MFA | ObjectKey / note |
|---|---|---|---|---|---|---|---|---|
| `user.create`/`update`/`delete`/`set_password` | | O | | — | | | ✓ | first owner via local ctl |
| `user.list` | | A | ✓ | — | | | | |
| `repo.create` | | A | | backups:write | ✓ | | ✓ | `repo:<repo_id>`; runs `restic init`; password via claim |
| `repo.delete` | | A | | backups:write | | | ✓ | `repo:<repo_id>`; refuses unresolved backup/panel recovery; otherwise exact acknowledgement required for recovery-dependent interrupted restores |
| `repo.list` | | RO | ✓ | backups:read | | | | |
| `schedule.list`/`set`/`enable`/`disable` | | A | list:✓ | system:read/write | | | | drives F18 |
| `ols.status` | | A | ✓ | system:read | | | | module (Phase 9, private per-site backend) |
| `ols.enable`/`ols.disable` | | O | | — | ✓ | ✓ | ✓ | site-scoped, auto-rollback |

**Internal** (not web/registry-reachable in the public scope map, called by `panel-web` handlers over
the socket from a **uid-authenticated** peer, i.e. the web uid, with an internal verb flag — not a
payload marker): `tokens.verify`, `deploy.hook`, `deploy.hook_create`/`list`/`delete`. These still
have `Registry` entries (invariant 3) with `Public=false, Scope="", Internal=true`; the arch test
counts them as registered, and the dispatcher refuses them unless the connection is the web peer. An
internal verb that acts on a **user-visible resource additionally enforces the forwarded session's
role** where its phase assigns one: `deploy.hook_create`/`list`/`delete` require the carried session to
be **≥ admin** (phase-8) on top of the web-peer gate; `tokens.verify` and `deploy.hook` are pure
peer-gated plumbing (no user session).

**HTTP status:** every code's HTTP status is the `HTTP` column of the F3 catalog in 00 (e.g. `interrupted` → 409, `unsupported` → 501, `precondition_failed` → 412).

**Excluded scopes** (`backups:restore`, `firewall:write`, `ssh:write`, `tokens:write`,
`system:power`) are never on an ordinary token; they require a user+MFA session or an automation-grant
token (F4). `firewall.confirm`/`revert` now carry `firewall:write` (above) so an automation-grant
apply can be confirmed instead of always auto-reverting. **Forbidden permanently:** `shell.execute`, run-command, write-arbitrary-root-path (no
entry, ever).

## Phase 4 lock amendment

Canonical existing-resource keys are site:<persisted_site_id> and db:<persisted_db_id>; create reservation keys are site:<validated_name> or db:<generated_name>. php.set uses site:<site_id>. Every DB operation resolves its parent database and optional persisted site after authorization, never from client-provided guessed bindings. For dbuser operations resolve dbuser_id to parent database first.

Keep the existing jobs.object_key as the canonical primary/audit key. Add one narrow shared lock-set helper used by DB operations, WordPress install, PHP/site mutations and site.delete: collect all required keys, deduplicate, acquire site keys first in bytewise order, then DB keys in bytewise order, release in reverse order. Hold them from post-resolution revalidation through effect, checkpoint and final metadata publication. Never wait for a site lock while holding a DB lock. Do not recursively acquire the queue's already-held primary lock; extend keyedlock admission to acquire the full approved set once, rather than layering incompatible helper locks. Non-Phase-4 jobs retain a singleton set.

For a DB attached to a site the set includes site:<id> and db:<id>. Detached DBs need only db:<id>. Before locks, reserve all generated ULIDs and names in trusted durable job identity metadata. WordPress creation acquires site:<name>, site:<reserved_id>, db:<generated_name> and db:<reserved_id> together, site category first and bytewise within each category, before any resource creation. Never add an earlier site key while holding a reservation/DB lock. If row allocation requires an initial reservation lock, release it, acquire the full ordered set and revalidate durable creating ownership before any external effect. DB create uses its generated name and persisted-ID alias together with its optional site key. Later operations share persisted-ID keys. Admission must persist resolved IDs/names in trusted durable arguments, and worker execution rechecks parent membership under locks. For site.delete enumerate attached DBs only after holding its site lock; attachment/create also requires that site lock. Acquire the resulting DB set in order and revalidate before any effect. If a plan's pre-resolved memberships changed, release all and fail conflict rather than acquire an out-of-order lock. This is a bounded lock-set extension, not a new workflow scheduler. Recovery obtains exactly the same protection from the journal identities.

This changes lock-set acquisition only, not registry roles, scopes, MFA, Slow or Effectful attributes. ssl.auto_set remains synchronous.
