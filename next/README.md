# NovaPanel Next

This foundation provides a loopback development preview of the Sites and Jobs workflows. The regular binary serves liveness and keeps the Sites and Jobs routes closed until sign-in is implemented. See the [Next architecture](../docs/next/architecture.md) and [issue #183](https://github.com/md-riaz/NovaPanel/issues/183).

## Build and run

Run these commands from a checkout with Go 1.27.4 and the Node version in [.node-version](.node-version). Run the executable as an unprivileged user. Node and npm are build-time tools. The binary embeds the compiled assets and templates.

```sh
cd next
npm ci
npm run build
go build -o bin/novapanel ./cmd/novapanel
go build -tags preview -o bin/novapanel-preview ./cmd/novapanel
```

On Windows, add `.exe` to both output names and use `npm.cmd` in PowerShell if script execution is restricted.

Generate a local app key once and set the URL to the address you will open. Keep the generated key private. Choose a separate key for any other instance.

```sh
export APP_KEY="$(./bin/novapanel key:generate --show)"
export APP_URL=http://127.0.0.1:8183
./bin/novapanel
```

For the development preview, stop the regular process, then start `./bin/novapanel-preview -preview` with the same environment. The preview flag works only in a preview build and with a loopback IP bind. Open [http://127.0.0.1:8183/sites](http://127.0.0.1:8183/sites). The create form validates and reviews inputs. It does not provision a site, save a record, or dispatch a job.

In PowerShell, set the variables with `$env:APP_KEY = (& .\bin\novapanel.exe key:generate --show).Trim()` and `$env:APP_URL = 'http://127.0.0.1:8183'`.

## HTTP boundary

- `GET /up` is Laravel Go's process liveness check. `GET /` redirects to Sites.
- Sites and Jobs own their browser routes. In the regular build, reads and writes with a valid CSRF token return `401`. The browser stack rejects writes with a missing or invalid token with `419`, including same-origin requests.
- Laravel Go reserves `/v1` for JSON, including the JSON `404` fallback. This milestone serves no versioned resources. Session sign-in, bearer tokens, and scoped access are deferred. Cross-origin access is disabled.

```sh
go test ./...
go test -tags preview ./...
go vet ./...
go vet -tags preview ./...
./bin/novapanel route:list --middleware
curl -i http://127.0.0.1:8183/up
curl -i http://127.0.0.1:8183/sites
curl -i http://127.0.0.1:8183/v1/sites
curl -i -X POST -H 'Sec-Fetch-Site: same-origin' http://127.0.0.1:8183/sites/create
curl -i -H 'Sec-Fetch-Site: same-origin' -d '_token=invalid' http://127.0.0.1:8183/sites/create
./bin/novapanel -preview
```

In Windows PowerShell, use `curl.exe` for the HTTP checks.

Expect `200`, `401`, a JSON `404`, two `419` responses, and startup refusal for the last command. The Go tests also register an Inventory package to exercise native route registration and shell navigation without Sites or Jobs changes.

## Framework reuse ledger

| Area | Laravel Go v0.2.0 | NovaPanel Next |
| --- | --- | --- |
| App and HTTP | App lifecycle, config, native package registration, web and API route groups, path binding, form validation, liveness, request logs, HTTP tests | Composition, navigation links, workload input rules, and public response semantics |
| Views and browser security | Embedded namespaced Go templates and assets, fragment responses, encrypted cookie sessions, CSRF fields and validation | HTMX behavior, Alpine CSP local state, CSP and no-store headers. A middleware adapter forces token validation because native CSRF otherwise accepts same-origin requests from their fetch metadata. HTTP tests cover missing, invalid, and valid tokens. |
| Authentication and policies | Session and request guards, and gates and policies, are available | No identity provider or token issuance in this slice. The signed-out boundary denies all protected access. Next owns account bootstrap and site-level permissions. |
| Data and background work | DB transactions, migrations, typed queues, events, and scheduling are available | Deferred until real Sites + Jobs admission. Next owns durable operation identity, replay and deduplication, and safe host effects. |
| Integrations and operations | HTTP client, tracing and testing fakes are available | External integrations, tracing configuration, secret-safe audits, and host verification are deferred. |

## Next slice

Add owner sign-in and introduce a typed static/PHP Create Site operation with one durable site ID and one public job ID. Expose the same operation through authorized browser and versioned JSON routes, and show the job's safe progress. Use SQLite migrations and native typed jobs, then verify the smallest host implementation on a disposable VPS with static content and an isolated PHP-FPM site behind Nginx.

Laravel Go v0.2.0 can report a queue push failure **after** the DB transaction commits. Commit the site intent, stable public job ID and idempotency mapping together. Acceptance for the next slice must inject this push failure, restart the app and prove the committed job becomes runnable, replay the original request and obtain the same public job ID, and deliver the same job twice with no duplicate host effect. The host contract also needs durable ownership and coverage for crash replay, update, deletion and concurrent requests. [Pinned queue documentation](../docs/next/references/laravel-go/upstream/docs/queues.md#jobs-and-database-transactions)
