# NovaPanel Next Starter Panel

NovaPanel manages Static/HTML and PHP 8.3 sites on a single VPS. The panel application and background worker run as separate unprivileged users. A local executor owns managed host effects. The public site listener is Nginx, and each PHP site has a private PHP-FPM socket.

- [Ubuntu 24.04 installation, reinstall, upgrades and rollback](INSTALL.md)
- [Next Sites and Jobs OpenAPI](openapi.yaml)
- [Architecture and local security boundary](../docs/next/architecture.md)

## Build

Use Go 1.27.4 and Node 24.13.0 with the committed locks. The binary embeds CSS, HTMX, Alpine CSP, and the Go templates. Node runs only during the build.

```sh
cd next
npm ci
npm run build
go test -mod=readonly ./...
go vet -mod=readonly ./...
go build -mod=readonly -o bin/novapanel ./cmd/novapanel
```

On Windows, use `npm.cmd` if PowerShell resolves npm to a blocked script. Use `bin/novapanel.exe` for the output. The Windows build can exercise the control plane with a real SQLite database. The privileged executor requires Linux.

## Local control-plane check

From `next/`, run the following as an unprivileged user with a private, disposable state directory. Keep the generated key private, preserve it when restarting, and use a fresh password supplied through the local console.

```sh
mkdir -p storage
export PANEL_DB_PATH="$PWD/storage/panel.sqlite"
export APP_URL=http://127.0.0.1:8183
export APP_KEY="$(./bin/novapanel key:generate --show)"
./bin/novapanel migrate --force
./bin/novapanel owner:bootstrap owner@example.test
./bin/novapanel serve
```

Open [http://127.0.0.1:8183](http://127.0.0.1:8183). This checks the regular dashboard and authentication. Jobs need the Linux worker and executor to affect sites. Follow the installer or disposable Docker lab instructions to start those components.

The dashboard listener accepts only loopback connections. For remote administration, use a private tunnel or an explicitly configured HTTPS reverse proxy, and set `APP_URL` to its HTTPS origin so session cookies are Secure. Site publication handles untrusted user files. Keep the panel state and executor socket out of every site root.

## Framework reuse

| Area | Laravel Go v0.2.0 | NovaPanel |
| --- | --- | --- |
| HTTP | Package registration, named route groups, binding, validation, response helpers, health and HTTP tests | Next's browser and JSON contracts, site input rules and operation semantics |
| Identity | Session guard and encrypted database sessions, hashing, CSRF and rate limiting | Single-owner admission, API token scope and revocation, permission checks at the service boundary |
| UI | Embedded views and assets, fragment responses | Keyboard-compatible HTMX forms, local disclosure, CSP and no-store policy. A small adapter forces the native CSRF token check even for requests bearing same-origin fetch metadata. |
| Data | SQLite driver, native migrations and transactions | Site and job identity, durable idempotency and reconciliation. Application intent lives in SQLite; the executor owns host provenance and replay. |
| Operations | Console, request logging and typed jobs where applicable | Privileged Unix-socket boundary, site runtime, safe diagnostics, filesystem backup and restore. Git providers, optional runtimes, event-driven extensions and Redis are deferred. |

## Job and deployment boundaries

Use a new `Idempotency-Key` for each intended API write. Retries of the same request reuse that key. Read or poll its public job ID to observe execution, including failures. A successful admission only promises durable intent. The worker reconciles committed operations even when an after-commit queue push fails. The runtime checks stable ownership and job identity before applying a host effect.

Application state, site files, runtime metadata, and backups must survive binary replacement. Use the rollback instructions for changes to either the binary or the database. Follow the Docker evidence in [issue #183](https://github.com/md-riaz/NovaPanel/issues/183) for the exact commit and gate results. Docker and real VPS acceptance are tracked independently.
