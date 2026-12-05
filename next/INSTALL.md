# Install NovaPanel Next Starter

Target: a **dedicated Ubuntu 24.04 VPS** with systemd, Nginx and PHP 8.3 FPM. This is not a legacy NovaPanel upgrade or a shared-host migration. Do not run the installer against an existing hosting control plane. VPS install, reboot and public ACME are separate release gates from the Docker lab.

## Build and install

From a trusted committed checkout, build on a trusted machine with Go 1.27.4 and Node 24.13.0. Use the target's Linux architecture (`amd64` below; use `arm64` on ARM). The regular binary embeds its assets; Node is not installed on the VPS.

```bash
cd next
npm ci && npm run build
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o bin/novapanel ./cmd/novapanel
git rev-parse HEAD
```

Transfer `bin/novapanel` and `deploy/` together from the same trusted release. On the fresh VPS, run `sudo bash deploy/install.sh install <commit-sha> bin/novapanel`. The script installs dependencies, creates service accounts and persistent directories, uses native `key:generate --show` and `migrate --force`, and enables services. A pre-existing enabled Nginx default site is refused without changes; review it and disable it yourself before retrying. The script unlinks only the package default symlink created by dependency installation on a clean host. Other Nginx/FPM definitions are not taken over; leave public ports free of competing listeners/defaults. Never run a workspace-writable script or binary as root.

| Path | Purpose |
| --- | --- |
| `/opt/novapanel/releases/<release-id>` | Immutable binary and unit templates; `current` selects the active release |
| `/etc/novapanel/novapanel.env` | Root-only stable secret and local configuration; keep `APP_KEY` across reinstalls |
| `/var/lib/novapanel/app` | Shared setgid workspace with SQLite including any WAL/SHM state; `novapanel-web` and `novapanel-worker` run separately in `novapanel-app` |
| `/var/lib/novapanel/runtime` | Root-owned runtime state and backups, site files with per-site access; neither app account reads or runs customer code |
| `/run/novapanel-runtime/host.sock` | Recreated on start; private to the root executor and the worker's account group |
| `/etc/nginx/conf.d`, `/etc/php/8.3/fpm/pool.d` | Root executor manages validated site configs; local per-site FPM sockets live under `/var/lib/novapanel/runtime/fpm/` |

Review `sudo systemctl status novapanel-{web,worker,runtime}.service` and `curl -fsS http://127.0.0.1:8183/up`. The executor is the only root NovaPanel process. Nginx and PHP-FPM masters run as root to bind ports and use unprivileged Nginx/site workers. Never point either app process at an alternate customer directory or give the dashboard the executor group.

## Owner, web access and certificates

Run framework commands as the web identity with the same environment and SQLite state as the services. Bootstrap only once, from a trusted operator terminal; enter the password at the concealed stdin prompt.

```bash
panel() {
  sudo systemd-run --quiet --wait --pty --collect \
    -p User=novapanel-web -p Group=novapanel-app -p UMask=0007 \
    -p WorkingDirectory=/var/lib/novapanel/app \
    -p EnvironmentFile=/etc/novapanel/novapanel.env \
    /opt/novapanel/current/novapanel "$@"
}
panel owner:bootstrap owner@example.com
panel token:create automation sites:read,jobs:read
```

Copy the one-time token securely; revocation is `panel token:revoke <id>`. Keep passwords/tokens out of shell arguments, output captures and logs. Dashboard application listener `PANEL_LISTEN` must be loopback. For initial administration, use an SSH tunnel (`ssh -NL 8183:127.0.0.1:8183 <vps>`) and visit `http://127.0.0.1:8183`. The default public Nginx host returns 404 and the dashboard stays on loopback. Continue using the SSH tunnel for dashboard access, or configure a dedicated trusted HTTPS reverse proxy with its own access policy. Configure `APP_URL` to the effective dashboard URL; using `https://` enables secure session cookies, so use a matching HTTPS access path.

`PANEL_PUBLIC_ADDRESS` defaults to `:80`; Nginx uses 443 for HTTPS, with PHP-FPM private. Set `PANEL_ACME_EMAIL`, optionally `PANEL_ACME_URL` for a deliberate staging CA, and `PANEL_PUBLIC_IP` if DNS should match an explicit address. `PANEL_DNS_RESOLVER` optionally sets the resolver's host and port. For an in-place change to the validation/listener settings, stop the panel first and consult the runtime ownership contract; do not edit the generated vhosts. Public HTTP-01 needs reachable port 80 and the correct DNS records. Site backups include files and required site metadata, not databases or a rollback snapshot of the VPS; removing a site retains independent backups, and restore requires an existing site.

The recovery unit restores any journaled on-disk configuration before Nginx or PHP-FPM starts. The runtime verifies the recovered configuration once the daemons are running. The web and worker share the authoritative admission database. A compromised web process able to write that database could authorize the worker to perform any supported typed host operation. The executor still validates each intent and accepts only the worker UID.

## Reinstall, upgrade and rollback

- **Reinstall:** rerun `sudo bash deploy/install.sh install <same-release-id> bin/novapanel` with the exact same bundle. It does not regenerate the key, overwrite SQLite, remove site data or reset the owner.
- **Before upgrading:** plan downtime. Stop web, worker and runtime, then take a coherent **host or disk snapshot**, including the app and runtime trees, `/etc/novapanel`, Nginx/FPM config, binaries, units and matching site OS account identities. Keep it private, verify it can be recovered, and retain the previous release. A SQLite-only backup cannot roll back root-owned host state.
- **Upgrade:** run `sudo bash deploy/install.sh upgrade <new-release-id> bin/novapanel` from the new bundle. It stops the panel, runs migrations as the web identity, switches release units and binary, and checks startup. On a migration/activation failure it attempts to restart the prior release without reverting persistent data. This is safe only when data/schema/runtime remain compatible; do not treat a successful process start as proof of compatibility. If a failed first install left enabled units running, stop them before troubleshooting.
- **Binary-only rollback:** run `sudo bash deploy/install.sh rollback <previous-release-id>` only after confirming the prior release supports the current schema/config/runtime state. It reinstalls the prior release's units and binary without reverse migrations. Otherwise stop the panel and recover the coherent pre-upgrade snapshot; expect to lose changes made since then. Do not copy an old SQLite file over live state or blindly run down migrations.
- **Nginx config compatibility:** On first startup, the new runtime atomically moves an exact managed `novapanel-starter-panel.conf` to `00-novapanel-starter-panel.conf`, before the site vhosts load. It refuses edited files or a destination collision. This is a runtime layout change: to return to a release that expected the old filename, recover the coherent pre-upgrade snapshot, not a binary-only rollback. If automatic reactivation fails, do not leave two panel configs in `conf.d`.
- **After either switch:** verify `/up`, the three unit journals (`sudo journalctl -u 'novapanel-*.service'`), owner authentication, a site response and worker completion. If the runtime rejects configuration drift, inspect the journal and resolve the discrepancy before making further host changes.

## Disposable Docker gate

Run `python next/lab/run.py --context <named-disposable-context> --authorize-endpoint <sanitized-endpoint> --commit <full-sha>` only after the engine owner approves mutations on that context. The runner refuses ambient/`default` routing and requires an exact sanitized endpoint match (e.g. `unix:///var/run/docker.sock` or `ssh://engine.example:22`, no SSH username). A matching argument is an **operator authorization**, not a test proving the engine is disposable. Never use a remote/shared engine carrying unrelated services. The selected engine needs outbound access for the image build; the test container has no network except loopback, published ports, host binds, Docker socket, or privileged mode. A pinned Pebble and local DNS responder map the synthetic `.test` names deliberately to the container loopback; the CA is test-only and is not installed globally.

The runner builds the regular app from a Git archive, uses real Nginx/PHP-FPM and the real executor under foreground supervision, checks scoped APIs and site responses, and restarts the worker and the same container with its owned state volume. It saves the commit, endpoint, commands, job evidence and logs to a local temporary directory and removes only resources matching this run's labels. It does not prune shared build caches. Restarting the same container preserves its managed OS accounts, configs and key; the volume alone is not sufficient to replace the container. systemd, Docker-engine-independent VPS acceptance, public DNS and real CA issuance are not verified by this gate.

For only the owner bootstrap smoke check, pass `bootstrap-smoke` to the lab image on an authorized disposable engine with `--network none` and fresh state. It migrates a fresh database and pipes a generated password to `owner:bootstrap` while the worker identity holds a SQLite connection open. It does not start services or count as Docker acceptance.

For the focused Nginx configuration regression, run the following from `next/` inside a disposable Linux environment with a real Nginx binary and root-owned test files:

```sh
NOVAPANEL_TEST_NGINX=/usr/sbin/nginx go test -mod=readonly -count=1 -v \
  ./internal/hostruntime -run 'Test(MigratePanelConfig|NginxStaticConfigColdStart)'
```

The test reproduces the old parse failure, checks that the exact managed file moves without overwriting another config, and cold-starts Nginx on temporary loopback ports to serve the saved Static site before an executor starts. This is not whole-panel Docker acceptance.

## One-shot GitHub acceptance (maintainer only)

Ordinary branch pushes and pull requests do not start the full Next Docker lab. Review the consolidated `next/laravel-go` diff, run the regular and preview build/test/vet checks and shell/Python checks locally, resolve every known review or readiness blocker, and freeze the candidate. Check that this commit is the current published `next/laravel-go` head. Then, and only when you authorize the full run, explicitly create and push one **lightweight** acceptance tag:

```sh
sha='<full-reviewed-40-character-sha>'
git fetch origin next/laravel-go &&
  test "$(git rev-parse FETCH_HEAD)" = "$sha" &&
  git tag "novapanel-docker-$sha" "$sha" &&
  git push origin "refs/tags/novapanel-docker-$sha"
```

Do not paste the tag commands until you have reviewed and approved that exact SHA. The tag is used instead of a repository-default-branch workflow so this setup does not modify `main`. Do not move/delete/recreate the tag or click rerun. The workflow rejects reruns and repeated attempts for the same SHA and publishes the existing isolated lab's evidence artifact. Diagnose a failure from that artifact and run again only on a new reviewed candidate after a separate decision. Docker acceptance is not proof of VPS install, systemd boot, or public ACME/DNS.
