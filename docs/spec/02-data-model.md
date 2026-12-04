# 02 — Data model (agent-owned SQLite)

Complete DDL for the control-plane DB (`/var/lib/novapanel/panel.db`, `0700 root`, D9). This is the
source of truth for every table a phase references. Conventions (F5): WAL; `PRAGMA foreign_keys=ON`;
**IDs are ULID strings** (`internal/id`, crockford base32); **timestamps are INTEGER unix-millis UTC**.
Migrations are forward-only SQL under `internal/store/migrations/NNNN_name.sql`, embedded
with `go:embed`, applied in a transaction, recorded in `schema_migrations`. A migration is **never
edited after it ships**; a test hashes each migration file and fails the build if a shipped hash
changed (integrity) or if applying `0001..N` to a fresh DB errors.

**Migration numbering is late-bound.** New schema arrives as the **next-free `NNNN_*.sql`, assigned at
merge/reconciliation** and described here by **content**, not by a reserved number. Shipped migrations are
**frozen**; `internal/store/migrations/hashes.json` is **append-only**; never reserve or pre-claim a
number during development.

**Migration map (shipped through 0007; later phases append at merge):**

| File | Content |
|---|---|
| `0001_init` | Phase-1 core |
| `0002_schedule_authority` | Phase-1 schedule authority |
| `0003_mfa` | Phase-2 MFA |
| `0004_api_tokens` | Phase-2 API tokens |
| `0005_sites` | Phase-3 sites, domains, certs |
| `0006_databases` | Phase-4 databases |
| `0007_session_expiry_indexes` | session-expiry GC indexes (F4 hardening) |
| `0008_phase4` | durable operations and WordPress bindings |
| `0009_php_first_create` | PHP operation kinds and account provenance |

Tables are grouped by the phase that introduces them; a later phase's `ALTER`/new table ships as a new
migration. `0001_init.sql` creates the Phase-1 core (identity, jobs, audit, secrets, settings).

## Phase 1 — core

```sql
CREATE TABLE schema_migrations (
  version   TEXT PRIMARY KEY,         -- "0001", applied in order
  hash      TEXT NOT NULL,            -- sha256 of the file at apply time (integrity)
  applied_at INTEGER NOT NULL
);

CREATE TABLE users (
  id            TEXT PRIMARY KEY,     -- ULID
  username      TEXT NOT NULL UNIQUE,
  email         TEXT NOT NULL,
  pw_phc        TEXT NOT NULL,        -- argon2id PHC string (F15/phase-2)
  role          TEXT NOT NULL CHECK (role IN ('owner','admin','read_only')),
  totp_secret   TEXT,                 -- sealed (F12); NULL = MFA not enrolled
  disabled      INTEGER NOT NULL DEFAULT 0,
  created       INTEGER NOT NULL,
  updated       INTEGER NOT NULL
);

CREATE TABLE backup_codes (            -- MFA recovery (phase-2)
  id        TEXT PRIMARY KEY,
  user_id   TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  code_phc  TEXT NOT NULL,            -- argon2id hash of a single-use code
  used_at   INTEGER
);

CREATE TABLE sessions (
  id            TEXT PRIMARY KEY,     -- ULID; the opaque token is this id + a secret, hashed below
  token_hash    TEXT NOT NULL,        -- sha256 of the session secret (sessions are high-entropy; no argon2 needed)
  kind          TEXT NOT NULL CHECK (kind IN ('anon','user','token')),
  user_id       TEXT REFERENCES users(id) ON DELETE CASCADE,
  role          TEXT,                 -- resolved role for a user session
  csrf_token    TEXT NOT NULL,        -- synchronizer CSRF token (F4); not a cookie
  mfa_at        INTEGER,              -- last TOTP verification (F4 reauth window)
  created       INTEGER NOT NULL,
  last_seen     INTEGER NOT NULL,
  idle_deadline INTEGER NOT NULL,
  abs_deadline  INTEGER NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);

CREATE TABLE jobs (
  id         TEXT PRIMARY KEY,
  verb       TEXT NOT NULL,
  args_json  TEXT NOT NULL,
  object_key TEXT NOT NULL,
  effectful  INTEGER NOT NULL DEFAULT 0, -- from Verb.Effectful at enqueue; recoverRunning reads it w/o the Registry
  actor      TEXT NOT NULL,             -- caller audit label at enqueue (job-side audit)
  role       TEXT,                      -- caller role at enqueue
  created_by TEXT,                      -- session/token id that created the job (owner may read/claim its own job)
  state      TEXT NOT NULL CHECK (state IN ('queued','running','done','failed')),
  step       TEXT NOT NULL DEFAULT '',
  attempts   INTEGER NOT NULL DEFAULT 0,
  progress   REAL NOT NULL DEFAULT 0,
  result_json TEXT,                   -- non-secret result only (F6)
  error      TEXT,
  code       TEXT,                    -- F3 code on failure
  created    INTEGER NOT NULL,
  updated    INTEGER NOT NULL,
  finished   INTEGER
);
CREATE INDEX idx_jobs_state ON jobs(state, created);
CREATE INDEX idx_jobs_object ON jobs(object_key);

CREATE TABLE job_events (
  id      TEXT PRIMARY KEY,
  job_id  TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  ts      INTEGER NOT NULL,
  msg     TEXT NOT NULL
);
CREATE INDEX idx_job_events_job ON job_events(job_id, ts);

CREATE TABLE job_claims (              -- show-once secret delivery (F6 claim)
  job_id     TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
  claim_hash TEXT NOT NULL,           -- sha256 of the one-time claim token
  nonce      BLOB NOT NULL,           -- the secret is sealed (F12) at rest here
  ciphertext BLOB NOT NULL,
  expires    INTEGER NOT NULL,        -- short TTL; row deleted on claim or expiry
  claimed    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE schedules (               -- the agent's internal scheduler (F18)
  id        TEXT PRIMARY KEY,
  verb      TEXT NOT NULL,            -- the verb to enqueue
  args_json TEXT NOT NULL,
  cron      TEXT NOT NULL,            -- OnCalendar-style spec
  state_json TEXT NOT NULL DEFAULT '{}', -- e.g. the rolling read-data-subset n
  next_run  INTEGER NOT NULL,
  enabled   INTEGER NOT NULL DEFAULT 1,
  last_run  INTEGER
);

CREATE TABLE events (                  -- audit (F11); mirror of the append-only file
  id         TEXT PRIMARY KEY,
  ts         INTEGER NOT NULL,
  actor      TEXT NOT NULL,
  role       TEXT,
  verb       TEXT NOT NULL,
  object_key TEXT,
  outcome    TEXT NOT NULL CHECK (outcome IN ('ok','refused','error')),
  code       TEXT,
  detail_json TEXT                     -- redacted (F12) before write
);
CREATE INDEX idx_events_ts ON events(ts);

CREATE TABLE secrets (                 -- F12 sealed blobs
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  nonce      BLOB NOT NULL,
  ciphertext BLOB NOT NULL,
  created    INTEGER NOT NULL
);

CREATE TABLE settings ( key TEXT PRIMARY KEY, value_json TEXT NOT NULL );
```

## Phase 2 — API tokens

```sql
CREATE TABLE api_tokens (
  id         TEXT PRIMARY KEY,        -- the <id> embedded in npat_<id>_<secret>
  name       TEXT NOT NULL,
  secret_phc TEXT NOT NULL,           -- argon2id hash of <secret>
  scopes     TEXT NOT NULL,           -- JSON array of scope strings (F4 / 01-rpc-and-verbs)
  automation INTEGER NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL REFERENCES users(id),
  created    INTEGER NOT NULL,
  expires    INTEGER,                 -- NULL = no expiry
  revoked    INTEGER NOT NULL DEFAULT 0,
  last_used  INTEGER
);

CREATE TABLE idempotency (             -- F4 (public API)
  id          TEXT PRIMARY KEY,        -- sha256(authenticated principal || NUL || key)
  job_id      TEXT REFERENCES jobs(id),-- set for async (202+job) mutations
  result_json TEXT,                    -- optional sealed F19 replay material for an admitted job
  payload_hash TEXT NOT NULL,          -- sha256(verb || NUL || args_json); mismatch → conflict (409)
  created     INTEGER NOT NULL         -- TTL enforced on read (default 24h)
);
```

These comments describe the current F4 behavior. Migration `0004_api_tokens.sql` and its checksum
remain frozen, and previously stored replay keys keep the same interpretation.

### Migration `0002_schedule_authority.sql` (Phase 1, forward-only)

`0001_init.sql` ships **byte-for-byte immutable** (the integrity test above enforces it); persisted
authority for the scheduler and for restart-safe job re-authorization lands as a **new** migration,
never a retrofit of `0001`. `jobs` already carries `effectful`, `actor`, `role`, `created_by`; this adds
the scope/automation snapshot so an effectful job resumed after a crash and an owner-bound claim check
(F19) authorize from **stored** authority, not a session that may be gone. `schedules` gains the owner's
authority so a firing (F18 `EnqueueScheduledJob`) runs as the stored owner without a live session.

**Worker admission clarification.** No schema migration is added. For directly dispatched jobs,
`role='token'` identifies a token and `scopes_json` contains its scopes; user/local-root jobs retain
the resolved role and empty scopes. Legacy token snapshots with an empty role and nonempty scopes
remain scope-checked. `jobs.automation` snapshots successful MFA admission: for tokens it is only
the token automation grant; for user/local-root it is set only after dispatch passes that verb's
fresh-MFA gate. The worker requires this snapshot for MFA verbs and never rechecks a live session.
This does not confer an automation grant on the user's session or schedules. Old MFA user jobs
with a false snapshot fail closed and must be submitted again. Schedules keep their existing
explicit automation-grant requirement.

```sql
-- jobs: persist the full authority snapshot captured at the agent boundary (F4/F6/F8 ruling)
ALTER TABLE jobs      ADD COLUMN scopes_json TEXT NOT NULL DEFAULT '[]'; -- token scopes at enqueue ([] for user/local-root)
ALTER TABLE jobs      ADD COLUMN automation  INTEGER NOT NULL DEFAULT 0; -- MFA admission snapshot (see below)

-- schedules: the stored owner the scheduler fires as (never re-derived from a live session — F18)
ALTER TABLE schedules ADD COLUMN actor       TEXT NOT NULL DEFAULT 'scheduler@local';
ALTER TABLE schedules ADD COLUMN role        TEXT;                        -- owner role at schedule.set
ALTER TABLE schedules ADD COLUMN scopes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE schedules ADD COLUMN automation  INTEGER NOT NULL DEFAULT 0;  -- 1 iff owner holds an automation grant
ALTER TABLE schedules ADD COLUMN owner_id    TEXT;                        -- created_by session/token id (NULL = system-seeded)
```

> `created_by` is the caller's **session/token id** (F4), never a `users.id` — the worker and
> `job.claim` key ownership off it; a uid-0 local caller is the reserved sentinel `local-root`
> (no `sessions` row), which can never equal a real session id.

### Migration `0003_mfa.sql` (Phase 2, forward-only)

Phase-2 MFA needs persistent TOTP replay prevention and a slot for an **un-confirmed** enrollment,
added without touching any shipped migration. `users.totp_secret` keeps its meaning (**NULL = not
enrolled**); the pending secret lives in a separate sealed column, so a half-enrolled user is still
"not enrolled" until `mfa.confirm`.

```sql
-- TOTP replay set: a time-step accepted within its window is never re-accepted (survives restart). F4/phase-2.
CREATE TABLE mfa_used (
  user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  step_counter INTEGER NOT NULL,        -- the TOTP time-step that was consumed
  used_at      INTEGER NOT NULL,
  PRIMARY KEY (user_id, step_counter)
);
-- pending enrollment held between mfa.enroll and mfa.confirm; sealed (F12); bounded expiry.
ALTER TABLE users ADD COLUMN totp_pending    TEXT;     -- sealed; NULL = no enrollment in progress
ALTER TABLE users ADD COLUMN totp_pending_at INTEGER;  -- enrollment start (ms); expired pending is treated as absent
```

- **`mfa.enroll`** seals the new secret into `totp_pending` (+`totp_pending_at`), replacing any prior
  **unconfirmed** pending; it **never** overwrites an active `totp_secret` (enroll on an already-enrolled
  user is refused — `mfa.disable` first). **`mfa.confirm`** verifies a TOTP against `totp_pending`, then
  **atomically** moves it into `totp_secret` and clears both pending columns. An expired `totp_pending`
  is treated as absent.
- `mfa_used` rows are pruned beyond the accepted skew window. Both `totp_secret` and `totp_pending` are
  agent-sealed (F12).

### Migration `0007_session_expiry_indexes.sql` (session hardening, forward-only)

Shipped through 0007 — `0005_sites`, `0006_databases`, `0007_session_expiry_indexes`; later phases append
at merge. This migration adds only the two session-expiry indexes below and its registered hash.

```sql
CREATE INDEX idx_sessions_idle_deadline_id ON sessions(idle_deadline, id);
CREATE INDEX idx_sessions_abs_deadline_id ON sessions(abs_deadline, id);
```

F4 pins one sweep per fresh anonymous mint, never reuse. Acquire the connection and SQLite write
lock before sampling the injected clock. Bind the same `now` to all four parameters of this DELETE,
then insert in the same short transaction, failing the mint if either operation fails:

```sql
WITH idle AS (
  SELECT id FROM sessions INDEXED BY idx_sessions_idle_deadline_id
  WHERE idle_deadline < ? ORDER BY idle_deadline, id LIMIT 256
), absolute AS (
  SELECT id FROM sessions INDEXED BY idx_sessions_abs_deadline_id
  WHERE abs_deadline < ? ORDER BY abs_deadline, id LIMIT 256
), doomed AS (
  SELECT id FROM (SELECT id FROM idle UNION SELECT id FROM absolute)
  ORDER BY id LIMIT 256
)
DELETE FROM sessions WHERE id IN (SELECT id FROM doomed)
AND (idle_deadline < ? OR abs_deadline < ?);
```

Each branch reads at most 256 covering-index candidates; the union deduplicates overlaps and the
id-ordered final limit caps deletion at 256. Retain live and exact-boundary rows of every kind.
GC's strict `< now` differs from authentication's `<= now` rejection. Verify this actual DELETE with
modernc SQLite `EXPLAIN QUERY PLAN`: both deadline covering indexes and the session primary-key
lookup must appear, without a full sessions scan. No loop, scheduler, config key, verb or credential
logging is added.

## Phase 3 — sites, domains, certs

**PHP limits (`php.set`):** per-site PHP limits and the computed `pm.max_children` persist in the
key-value store keyed **`site:php_limits:<id>`** (JSON), **not** a `sites` column (do not add one).

```sql
CREATE TABLE sites (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL UNIQUE,  -- ^[a-z][a-z0-9-]{1,30}$ ; == the unix user name
  type         TEXT NOT NULL CHECK (type IN ('static','php','wordpress')),
  stack_driver TEXT NOT NULL DEFAULT 'nginx',
  docroot      TEXT NOT NULL,         -- /srv/sites/<name>/public
  php_version  TEXT,                  -- NULL for static
  force_https  INTEGER NOT NULL DEFAULT 0,
  hsts_max_age INTEGER NOT NULL DEFAULT 0,  -- 0 = no HSTS; set by site.update (owner), only served in render state 3
  cert_source  TEXT NOT NULL DEFAULT 'none' CHECK (cert_source IN ('none','letsencrypt','manual')),
  ssl_auto     INTEGER NOT NULL DEFAULT 1,  -- Let's Encrypt auto-renew; always ignored for a manual cert
  maintenance  INTEGER NOT NULL DEFAULT 0,
  status       TEXT NOT NULL DEFAULT 'creating' CHECK (status IN ('creating','active','failed','deleting')),  -- lifecycle (F6); site.list/get return it
  lifetime_state TEXT NOT NULL DEFAULT 'served' CHECK (lifetime_state IN ('provisioning','served')), -- Phase 4: irreversible serving disposition
  config_hash  TEXT,                  -- hash of the last rendered nginx config (skip-reload compare)
  created      INTEGER NOT NULL,
  updated      INTEGER NOT NULL
);

CREATE TABLE domains (
  id         TEXT PRIMARY KEY,
  site_id    TEXT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  fqdn       TEXT NOT NULL UNIQUE,
  is_primary INTEGER NOT NULL DEFAULT 0,
  cert_state TEXT NOT NULL DEFAULT 'none' CHECK (cert_state IN ('none','issued','expired')),
  cert_staging INTEGER NOT NULL DEFAULT 0,  -- 1 = cert is from the ACME staging CA → NOT valid for force-HTTPS
  cert_not_after INTEGER,
  created    INTEGER NOT NULL
);
CREATE INDEX idx_domains_site ON domains(site_id);

CREATE TABLE redirects (
  id       TEXT PRIMARY KEY,
  site_id  TEXT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  source   TEXT NOT NULL,            -- path or host
  target   TEXT NOT NULL,
  code     INTEGER NOT NULL CHECK (code IN (301,302))
);
```

Existing sites and ordinary creations default to `served`; only the future fresh WordPress creation path may insert `provisioning`. The `provisioning` to `served` transition is committed before enabling serving, and a database trigger forbids reversal. `provisioning` is reserved for a never-served account bound to its original managed lifetime.

ACME account key + registration are stored in `secrets` (name `acme:account`). TLS cert/key live on
disk under `tls_dir/<fqdn>/` (versioned dir + symlink swap, B-D9), not in the DB.

## Phase 4 databases, PHP limits and bounded recovery

The shipped migration map above assigns databases to `0006_databases`, session expiry indexes to `0007_session_expiry_indexes`, Phase 4 bindings and operations to `0008_phase4`, and PHP operation kinds and account provenance to `0009_php_first_create`. A later migration detaches retained account provenance on site deletion: `site_id` becomes nullable with `ON DELETE SET NULL`, while all other identity fields remain immutable and provenance rows cannot be deleted. Retired rows remain in the UID allocation history; account names are unique among live provenance rows, so a retired name can be allocated again with a new UID. Shipped migrations remain unchanged.

```sql
CREATE TABLE databases (
  id        TEXT PRIMARY KEY,
  site_id   TEXT REFERENCES sites(id) ON DELETE SET NULL, -- NULL = detached DB (valid). Verb policy: site.delete refuses attached databases unless explicit purge_databases=true; SET NULL is a defensive backstop only. site-bound create/delete also lock site:<site_id> (F20.7).
  name      TEXT NOT NULL UNIQUE,    -- ^[a-z][a-z0-9_]{1,46}$ (generated)
  engine    TEXT NOT NULL DEFAULT 'mariadb',
  created   INTEGER NOT NULL
);
CREATE TABLE db_users (
  id        TEXT PRIMARY KEY,
  db_id     TEXT NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
  username  TEXT NOT NULL UNIQUE,    -- bound to '...'@'127.0.0.1'
  host      TEXT NOT NULL DEFAULT '127.0.0.1',
  owner     INTEGER NOT NULL DEFAULT 0,  -- the account database.create made; database.rotate_password{db_id} targets it
  created   INTEGER NOT NULL
);
-- Exactly one owner per database: database.create inserts owner=1, dbuser.create owner=0, dbuser.delete
-- refuses the owner (delete the database to remove it). rotate_password{db_id} rotates the owner.
CREATE UNIQUE INDEX idx_db_users_owner ON db_users(db_id) WHERE owner=1;
CREATE TABLE wordpress_bindings (
  site_id TEXT PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
  db_id TEXT NOT NULL UNIQUE,
  FOREIGN KEY(db_id) REFERENCES databases(id)
);
CREATE TABLE phase4_operations (
  job_id TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE RESTRICT,
  kind TEXT NOT NULL CHECK(kind IN ('database_create','database_rotate','dbuser_create','wordpress_install','site_delete','database_delete','dbuser_delete','php_set','php_site_create','site_update')),
  site_id TEXT,
  db_id TEXT,
  checkpoint TEXT NOT NULL CHECK(checkpoint IN ('prepared','teardown_started','db_applied','verification_in_progress','verified_resumable','security_failed','config_published','verified','done','expired')),
  identities_json TEXT NOT NULL,
  reconciled INTEGER NOT NULL DEFAULT 0 CHECK(reconciled IN (0,1)),
  nonce BLOB,
  ciphertext BLOB,
  expires INTEGER NOT NULL,
  updated INTEGER NOT NULL,
  CHECK((nonce IS NULL)=(ciphertext IS NULL)),
  CHECK(checkpoint <> 'done' OR ciphertext IS NULL)
);
CREATE INDEX idx_phase4_operations_expiry ON phase4_operations(expires,job_id);

CREATE TABLE phase4_operation_children (
  job_id TEXT NOT NULL REFERENCES phase4_operations(job_id) ON DELETE RESTRICT,
  ordinal INTEGER NOT NULL,
  child_kind TEXT NOT NULL,
  checkpoint TEXT NOT NULL,
  status TEXT NOT NULL CHECK(status IN ('pending','committed','failed')),
  typed_error TEXT,
  identities_json TEXT NOT NULL,
  bracket_engaged INTEGER NOT NULL DEFAULT 0 CHECK(bracket_engaged IN (0,1)),
  journal_ref TEXT,
  updated INTEGER NOT NULL,
  PRIMARY KEY(job_id,ordinal)
);
CREATE TRIGGER phase4_child_no_rewind BEFORE UPDATE OF status, checkpoint, identities_json ON phase4_operation_children
  WHEN OLD.status IN ('committed','failed') AND
       (NEW.status IS NOT OLD.status OR NEW.checkpoint IS NOT OLD.checkpoint OR
        NEW.identities_json IS NOT OLD.identities_json)
  BEGIN SELECT RAISE(ABORT,'child status cannot rewind'); END;
CREATE TRIGGER phase4_bracket_no_rewind BEFORE UPDATE OF bracket_engaged ON phase4_operation_children
  WHEN OLD.bracket_engaged = 1 AND NEW.bracket_engaged <> 1
  BEGIN SELECT RAISE(ABORT,'bracket intent cannot rewind'); END;

```

Each database and its owner account are inserted atomically; the partial unique index enforces at most one owner. WordPress bindings are validated against the site's database in typed transactions. PHP limits and the computed child cap are stored under site:php_limits:<id> as specified above.

**PHP journal amendment (delegated architecture decision):** The PHP settings mutation needs its own durable operation identity to recover the original and desired state under the site lock; a generic job cannot safely establish that recovery. The shipped `0009_php_first_create` migration extends the Phase 4 operation kind CHECK with `php_set` and `php_site_create`. Shipped migrations are immutable.

For `php_set`, bind immutable `site_id`, original and desired PHP version and the complete original and desired `memory_mb`, `upload_mb`, `max_exec_sec` tuples in strictly validated, secret-free `identities_json`; partial request limits are merged and validated before durable preparation. Do not use this kind for site creation or other lifecycle mutations. Persist the intent at `prepared` before effects, with the existing expiry and original job identity. Under the same ordered site lock and recovery admission, use `config_published` only after atomic configuration publication, `verified` only after F8 validation/reload and probes, then `done`; F8 failure reverts and verifies the original configuration, or retains unresolved recovery and blocks conflicting mutation. Recovery uses the original journal and exact snapshots, never a reconstructed request. For a standalone `php_set` job, in the terminal SQLite transaction atomically commit the desired PHP metadata, job result/state and journal completion, with publication-audit state as required by the supported maintenance policy. Standalone `php_set` terminal atomicity is unchanged. F11 audit is file-first and mirrored/replayed with stable IDs: audit file writes and SQLite are not one atomic transaction; intent/final acknowledgement gates and in-doubt recovery remain mandatory. This is a contract for future implementation, not evidence of runtime or security acceptance.

**Composite `site.update` journal amendment (#137).** The disruptive dimensions are PHP and domain/TLS. `php_version` alone, with no other mutable field, delegates to `php.set` unchanged. A single domain, force HTTPS, HSTS, or maintenance field stays on the existing single-field `site.update` path. Every multi-field combination uses the composite driver. The auto-maintenance bracket is added only when both disruptive dimensions are present: `php_version` and at least one of `primary_domain_id`, `force_https`, or `hsts_max_age`. Fewer than two disruptive dimensions have no auto-bracket. The caller's explicit maintenance value is always applied as the terminal metadata state. For example, `php_version` plus `maintenance` uses the composite driver with a `php_change` child and terminal maintenance metadata application, without an auto-bracket. The next-free migration (currently `0016`) extends the shared `phase4_operations.kind` CHECK with the new `site_update` kind by the table-rebuild technique used in `0009`; shipped migrations remain immutable. The parent uses only existing checkpoints `prepared` → `verified` → `done`; progress belongs to the child table above. Each child's `identities_json` is validated secret-free JSON bound to its job and ordinal, and the table has no secret columns. A PHP child has its own durable recovery identity: the original and desired PHP version and complete original and desired `memory_mb`, `upload_mb`, `max_exec_sec` tuples. Write that snapshot ahead at the child `prepared` checkpoint before any effect. Its child-local checkpoints are `prepared` → `config_published` → `verified`. Once a child is `committed` or `failed`, its status, checkpoint and identities are immutable, enforced by the trigger above.

For PHP as an ordered child of a composite `site.update`, commit the desired PHP metadata and that child's status, checkpoint and journal completion atomically in one SQLite transaction while the parent job remains running; do not commit the parent job result/state there. This preserves no-partial-publish: PHP metadata and the child journal-complete record become visible together, so recovery skips a committed child. A crash between the PHP effect and child commit reuses the same durable original/desired snapshot as standalone recovery. Child status, checkpoint and journal completion likewise commit atomically for every child.

A child is terminal when committed or failed; recovery skips both and never re-runs either. A transient error retries the pending child. Before parent terminalization, a permanent productive child failure durably commits the child's `failed` status, typed error and journal in its own transaction. Forward progress stops at that child: no later pending productive child starts. On replay, any failed child deterministically routes straight to failure finalization. Record each other pending productive child as `failed` with typed error `not_attempted` and its journal before terminalization, so the aggregate explicitly identifies skipped work. The maintenance restore finalizer is the single terminal maintenance write and always runs on every terminal path, success or failure, to apply the caller-desired on/off value. It is not a productive effect and is never skipped after a productive-child failure; pending explicit maintenance is resolved by this finalizer. For an unbracketed composite with maintenance omitted, the desired value is the existing value; for a bracketed composite, omitted means false.

Before the `maintenance_on` effect, durably set `bracket_engaged=1` on its prepared child, with its `maintenance_off` finalizer already present; this is the write-ahead expiry-exempt intent, analogous to `teardown_started`, and cannot rewind. From that commit until the restore child is committed, neither done nor failed is permitted and the composite remains in the roll-forward set, exempt from terminal expiry by the predicate below even if `maintenance_on` has not committed. Each resumed composite checks expiry using the injected clock before every external effect; an expired, non-exempt operation does not continue effects. The maintenance-on effect is idempotent, so replay after effect but before child commit re-drives it and converges. There is no window where the auto-maintenance effect has occurred but expiry can terminally fail the job. A restore failure is transient: return `ErrRetry`, requeue, and re-drive the pending idempotent finalizer. A genuinely unrecoverable restore is surfaced for authorized reconcile under the existing unreconciled-recovery disposition below, remains unreconciled and blocks conflicting mutation; exemption never replaces that resolution path. A permanent productive child failure terminalizes the parent as failed only after the finalizer commits. In the parent terminal transaction, `CompleteOperation` asserts every child is committed or failed and atomically commits parent job result/state, parent journal `done`, and the aggregate of child statuses. Earlier committed effects remain applied. Standalone `php_set`, `ssl.*`, `database.*`, and single-field `site.update` contracts remain unchanged.

No plaintext password column is added. The operation payload is F12-sealed and contains generated credentials, salts, bound identities and desired protected-config bytes or equivalent typed fields. site_id/db_id are historical operation identifiers, deliberately not cascading FKs. The journal cannot disappear when its resource is removed. Nonsecret checkpoints are `prepared`, `db_applied`, `config_published`, `verified`, `done`, `expired`; delete uses `prepared`, `db_applied`, `done`. There is no separately committed claim_published state. Each mutation first ensures the recorded postcondition, then records its checkpoint, so a crash between effect and checkpoint reuses the same credential and identifiers. A DB transaction is not held during external IO. Except for the composite child transaction specified above, commit verified metadata, completed job state/result, F19 sealed claim, journal done and recovery nonce/ciphertext removal in one SQLite transaction. For deletes the same transaction omits the claim. Rollback exposes none of these changes. Integrate this typed terminal method with the existing completion-audit boundary and preserve its consumed-claim exception. A done operation never republishes a consumed/expired claim. This requires a typed atomic store method, not separate best-effort writes.

Set operation expiry at preparation +24 hours, not extended by retries. Destructive teardown records `teardown_started` before its first irreversible effect; once recorded, the journal remains in the roll-forward set and is exempt from terminal expiry until all external objects and SQLite rows are removed. Unstarted deletion may expire normally. Before each external mutation/restart, check expiry using the injected clock. Active operation records block conflicting mutation admission even while a crashed/failed job awaits recovery. Do not permit jobs retention deletion while a journal references it. Clear nonce/ciphertext at successful claim publication, or at verified terminal cleanup for jobs without claims. On startup before mutation admission opens, and once per minute thereafter, select at most 100 expired unfinished operations with the SQL below. In one transaction per bounded batch, set checkpoint=expired and fail only their still-unfinished jobs with code=interrupted and a sanitized expiry message. Preserve sealed credentials if application may have occurred, until a claim is published or non-application is proven. Never alter a done operation or completed job. Expired, unreconciled operations block only their conflicting resources until an authorized reconcile verifies a consistent or explicitly failed non-serving disposition and sets reconciled=1. Done and reconciled expired tombstones do not block admission. Use precondition_failed for bound-DB/primary-user refusals, not_found for unknown initial targets, conflict for ownership/membership/collision changes, locked for active conflicting operation, interrupted for expired recovery, and agent_error for integrity/custody failures. Ciphertext removal is logical erasure; WAL/backups may retain old encrypted bytes, never plaintext. Keep bounded nonsecret tombstones until normal job retention removes them via explicit deletion ordering, after reconciliation where needed. Expiry during inconsistent DB/config state leaves the site failed and non-serving; a fresh authorized rotation with a new sealed password must reconcile DB/config before reactivation. Do not delete the last recoverable ciphertext early while continuing the old operation. No permanent credential vault, automatic renewed expiry or rollback to guessed credentials.

`identities_json` is canonical, validated nonsecret JSON bound immutably to job_id and kind. It contains the resource IDs, validated MariaDB names and exact account username/host pairs, original optional site ID and deletion flags. Do not include credentials. `database_delete` snapshots its DB and every managed account; `dbuser_delete` snapshots its parent DB, target account and primary/binding refusal checks. `site_delete` snapshots all attached managed DB/accounts under its site lock before effects. Retain this same journal after deleting resource rows. A restart may ensure absence only of these recorded identities; never re-resolve an unknown name to adopt another resource. No second scheduler or permanent secret store. Delete checkpoints commit after each ensure-absent effect, and final resource-row cleanup, job done and journal done commit atomically. No claim is created for deletion.

Expiry query, bound now is injected unix-ms, with the terminal filter applied before the limit:

```sql
SELECT job_id FROM phase4_operations INDEXED BY idx_phase4_operations_expiry
WHERE expires <= ? AND checkpoint NOT IN ('done','expired')
  AND NOT (kind IN ('site_delete','database_delete','dbuser_delete')
           AND checkpoint IN ('teardown_started','db_applied'))
  AND NOT (kind = 'site_update' AND EXISTS (
    SELECT 1 FROM phase4_operation_children c
    WHERE c.job_id = phase4_operations.job_id AND c.child_kind = 'maintenance_on'
      AND c.bracket_engaged = 1) AND NOT EXISTS (
    SELECT 1 FROM phase4_operation_children c
    WHERE c.job_id = phase4_operations.job_id AND c.child_kind = 'maintenance_off'
      AND c.status = 'committed'))
ORDER BY expires,job_id LIMIT 100;
```

A composite `site_update` with an unreconciled `agent_error` integrity disposition remains non-terminal and expiry-exempt until its maintenance finalizer commits. After an authorized verifier establishes a consistent or explicitly failed non-serving disposition under the journal locks, reconcile may atomically mark it failed and set its journal to `expired`, `reconciled=1`; the existing expired-operation path is unchanged.

Preparation expiry is exactly now + 86400000 ms. Claim delivery TTL starts at actual atomic publication per F19, not preparation. An expired operation cannot continue old external mutations; begun destructive teardown and a composite with write-ahead bracket intent and unfinished restore remain unexpired and roll forward. A fresh authorized operation may reconcile only after resolving the old blocker under the complete lock set.

## Phase 5 — deploys, cron, ssh

```sql
CREATE TABLE deploys (
  id        TEXT PRIMARY KEY,
  site_id   TEXT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  repo_url  TEXT NOT NULL,
  branch    TEXT NOT NULL,
  sha       TEXT,                    -- the pinned, deployed commit
  state     TEXT NOT NULL,
  created   INTEGER NOT NULL
);
CREATE TABLE cron_jobs (
  id        TEXT PRIMARY KEY,
  site_id   TEXT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  schedule  TEXT NOT NULL,          -- OnCalendar form
  argv_json TEXT NOT NULL,          -- validated argv array
  unit_name TEXT NOT NULL,          -- novapanel-cron-<site>-<id>
  enabled   INTEGER NOT NULL DEFAULT 1,
  created   INTEGER NOT NULL
);
```
A per-site deploy key is stored sealed (`secrets` name `deploy:<site_id>`). SSH public keys live in
the site user's `authorized_keys` on disk, not the DB.

## Phase 6 — backups, firewall

```sql
CREATE TABLE repos (
  id        TEXT PRIMARY KEY,
  name      TEXT NOT NULL UNIQUE,
  kind      TEXT NOT NULL CHECK (kind IN ('local','sftp','s3')),  -- B2 via s3-compat endpoint
  role      TEXT NOT NULL DEFAULT 'site' CHECK (role IN ('site','panel')), -- exactly one 'panel' repo (self-backup)
  location  TEXT NOT NULL,          -- restic repo string
  retention_json TEXT NOT NULL DEFAULT '{"keep_daily":7,"keep_weekly":4,"keep_monthly":6}',
  created   INTEGER NOT NULL
);  -- repo password + object-store/sftp creds stored sealed (secrets names repo:<id>:password / repo:<id>:s3 / repo:<id>:sftp)
CREATE TABLE webhook_deliveries (    -- replay seen-set for deploy.hook (B-D1); pruned past the window
  id        TEXT PRIMARY KEY,        -- hook_id || ':' || signature
  seen_at   INTEGER NOT NULL
);
CREATE TABLE backups (
  id          TEXT PRIMARY KEY,
  repo_id     TEXT NOT NULL REFERENCES repos(id),
  target_kind TEXT NOT NULL CHECK (target_kind IN ('site','db','panel')),
  target_ref  TEXT NOT NULL,
  snapshot_id TEXT,                 -- restic snapshot id
  bytes       INTEGER,
  state       TEXT NOT NULL,
  created     INTEGER NOT NULL
);
CREATE TABLE fw_pending (            -- an armed firewall change awaiting confirm (B-D7)
  id          TEXT PRIMARY KEY,
  snapshot_path TEXT NOT NULL,      -- captured ruleset to revert to
  revert_unit TEXT NOT NULL,        -- the transient systemd timer unit name
  deadline    INTEGER NOT NULL,
  confirmed   INTEGER NOT NULL DEFAULT 0
);
```

Repository readiness is derived from the durable `repo.create` job whose `object_key` is `repo:<repos.id>`:
`queued`/`running` → `pending`, `done` → `ready`, `failed` → `failed`. A repo with no matching create job
(including a legacy row) is `failed`/unproven and must fail closed. No extra readiness column or migration is
needed; the resource ULID, sealed secrets, and job state are the durable contract. The matching `repo.create`
job is the durable readiness proof and must not be pruned while its repo exists. The current code has no
general job-pruning mechanism, so this ruling adds no pruning machinery. Automatic retries of interrupted
attempts reuse the same sealed credentials; a terminally failed create job remains failed and retained, with
no public retry endpoint.

## Phase 7 — integrations (DNS)

```sql
CREATE TABLE integrations (
  id        TEXT PRIMARY KEY,
  kind      TEXT NOT NULL,          -- 'cloudflare'
  name      TEXT NOT NULL,
  config_json TEXT NOT NULL,        -- non-secret (zone ids, etc.)
  created   INTEGER NOT NULL
);  -- provider API token stored sealed (secrets name integration:<id>:token)
CREATE TABLE dns_zones (
  id            TEXT PRIMARY KEY,
  integration_id TEXT NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
  zone          TEXT NOT NULL UNIQUE,
  provider_zone_id TEXT NOT NULL,
  created       INTEGER NOT NULL
);
CREATE TABLE dns_records (
  obj_id             TEXT PRIMARY KEY,            -- row ULID = F20 provenance identity (never name/existence)
  zone_id            TEXT NOT NULL REFERENCES dns_zones(id) ON DELETE CASCADE,
  type               TEXT NOT NULL,               -- A|AAAA|CNAME|TXT|MX
  name               TEXT NOT NULL,               -- fqdn
  value              TEXT NOT NULL,
  ttl                INTEGER NOT NULL,            -- 1 = auto
  priority           INTEGER NOT NULL DEFAULT 0,  -- MX only
  proxied            INTEGER NOT NULL DEFAULT 0,  -- A/AAAA/CNAME only (server-guarded)
  provider_record_id TEXT,                        -- provider id, recorded after create confirms
  phase              TEXT NOT NULL,               -- reserved|created|updating|deleting (F20 provenance phase)
  reconciled         INTEGER NOT NULL DEFAULT 0,
  conflict_error     TEXT,
  created            INTEGER NOT NULL,
  updated            INTEGER NOT NULL
);  -- F20 provider-side provenance = obj_id stamped in the record comment (novapanel:obj_id=<obj_id>)
```

## Phase 8 — webhooks

```sql
CREATE TABLE webhooks (
  id        TEXT PRIMARY KEY,       -- the <hook_id> in the public URL
  site_id   TEXT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  branch    TEXT NOT NULL,
  created   INTEGER NOT NULL
);  -- per-hook HMAC secret stored sealed (secrets name webhook:<id>)
```

## Phase 9 — modules

```sql
CREATE TABLE module_state (
  name      TEXT PRIMARY KEY,       -- 'ols', 'mail', 'powerdns', 'ftp', 'docker'
  enabled   INTEGER NOT NULL DEFAULT 0,
  config_json TEXT NOT NULL DEFAULT '{}',
  updated   INTEGER NOT NULL
);
```

## Migration integrity test (A6)

A unit test (runs in CI, no root): applies `0001..N` to a fresh in-memory/temp DB and asserts success;
recomputes each file's sha256 and compares to `schema_migrations.hash` fixtures committed alongside, so
editing a shipped migration fails the build. New schema always arrives as a new `NNNN_*.sql`.
