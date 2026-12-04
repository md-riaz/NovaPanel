# VPS panel case studies

Source snapshots inspected 2026-12-04. These are original research notes and pointers, not a code import, penetration test, performance benchmark, or endorsement. The observations below are source-level unless marked product reference. Recommendations and acceptance checks are for NovaPanel, not claims that competitors pass them. No competitor code, modules, icons, installer scripts or dependencies are copied into this repo.

| Question | Strong reference | NovaPanel choice |
| --- | --- | --- |
| Can a user create a normal website without learning service topology? | aaPanel catalog and CloudPanel product flows | App type → source → domain → review/deploy; show missing dependencies only when needed |
| Where does API authorization belong? | CyberPanel ownership checks; Coolify scoped HTTP routes | Laravel Go auth/policies and explicit object checks; browser and API share application operations |
| How should the panel interact with the host? | Hestia templates and explicit operational commands | Nginx edge, private engines, typed capability executor and dry-run/validate/apply patterns |
| How should deployment continue after the request? | Coolify deployment job and queue; Dokploy deployed-service and queue model | Stable job resource and logs, commit-pinned input, durable dispatch and safe replay |

## aaPanel: optional software catalog

- **Evidence:** [plugin manager](https://github.com/aaPanel/aaPanel/blob/d31df7bda9a90d444d83ee9aa1a1c3d7b95e42ee/class/panelPlugin.py) checks dependencies, resource limits and install eligibility, then exposes install/uninstall paths. [Site management](https://github.com/aaPanel/aaPanel/blob/d31df7bda9a90d444d83ee9aa1a1c3d7b95e42ee/class/panelSite.py) is distinct from the catalog.
- **Take:** make PHP, Redis and additional engines visible with status, dependencies, versions and disk requirements, and install them only on demand. Present start/stop/restart/logs as a Processes screen backed by systemd before adding an optional Supervisor integration.
- **Avoid:** runtime download of arbitrary plugin code as root. aaPanel's [repository license](https://github.com/aaPanel/aaPanel/blob/d31df7bda9a90d444d83ee9aa1a1c3d7b95e42ee/license.txt) restricts public release of modifications; treat it as a public-source product study, not unrestricted OSS.
- **Check:** a fresh VPS has none of the optional engines; adding Redis leaves it private; removing a runtime needed by a project explains the dependency and refuses.

## CyberPanel: site ownership and engine controls

- **Evidence:** [ACL manager](https://github.com/usmannasir/cyberpanel/blob/7ea4850284bb9f874212651dc345b9c04f8b7ef7/plogical/acl.py) defines role capabilities and ownership helpers. [API views](https://github.com/usmannasir/cyberpanel/blob/7ea4850284bb9f874212651dc345b9c04f8b7ef7/api/views.py) combine endpoint authentication with specific checks for operations such as website-package changes. [License](https://github.com/usmannasir/cyberpanel/blob/7ea4850284bb9f874212651dc345b9c04f8b7ef7/LICENSE): GPLv3 text.
- **Take:** separate platform admin rights, site membership and automation-token scope. Authorizing a request must include checking the target resource, not just the permission string.
- **Avoid:** shared-hosting/reseller ACL breadth, a separate API identity system, and treating CyberPanel's engine layout as proof that OLS caching works behind NovaPanel's Nginx edge.
- **Check:** a developer assigned Site A cannot use the same API operation on Site B; neither the HTMX shell nor changing a resource ID bypasses the policy.

## HestiaCP: explicit operations and config generation

- **Evidence:** [API entry point](https://github.com/hestiacp/hestiacp/blob/22dfdf95745d74bdf8d9addafa0efa22f57b2356/web/api/index.php) has access-key handling and allowed-IP checks. [Access-key creation](https://github.com/hestiacp/hestiacp/blob/22dfdf95745d74bdf8d9addafa0efa22f57b2356/bin/v-add-access-key), [web-domain rebuild](https://github.com/hestiacp/hestiacp/blob/22dfdf95745d74bdf8d9addafa0efa22f57b2356/bin/v-rebuild-web-domain) and [web templates](https://github.com/hestiacp/hestiacp/tree/22dfdf95745d74bdf8d9addafa0efa22f57b2356/install/deb/templates/web/nginx) make operations inspectable. [License](https://github.com/hestiacp/hestiacp/blob/22dfdf95745d74bdf8d9addafa0efa22f57b2356/LICENSE): GPLv3 text.
- **Take:** keep declarative site intent and deterministic per-engine renderers. Show a documented API scope model and an audit trail of what was requested.
- **Avoid:** API that accepts command names or makes shell commands its service contract. NovaPanel's admin needs site actions, not root command execution.
- **Check:** an invalid generated config cannot replace the active one or interrupt other sites; restarting during apply recovers or leaves the last known-good config in place.

## Coolify: deployment API, queue and Git providers

- **Evidence:** [API routes](https://github.com/coollabsio/coolify/blob/7c6767c37129fdf9acb28dac3132f4f30fdd3a91/routes/api.php) layer token/team/ability middleware; [GitHub webhook](https://github.com/coollabsio/coolify/blob/7c6767c37129fdf9acb28dac3132f4f30fdd3a91/app/Http/Controllers/Webhook/Github.php) handles signed events and commit information; [deployment queue record](https://github.com/coollabsio/coolify/blob/7c6767c37129fdf9acb28dac3132f4f30fdd3a91/app/Models/ApplicationDeploymentQueue.php) and [job](https://github.com/coollabsio/coolify/blob/7c6767c37129fdf9acb28dac3132f4f30fdd3a91/app/Jobs/ApplicationDeploymentJob.php) separate request from long-running work. [License](https://github.com/coollabsio/coolify/blob/7c6767c37129fdf9acb28dac3132f4f30fdd3a91/LICENSE): Apache-2.0.
- **Take:** one application service for deploy from browser, API or Git event; stable job ID, staged status and redacted logs. Provider adapters normalize events after authentication.
- **Avoid:** assuming a remote SSH/Docker deployment path, a branch-head re-resolution, or Coolify's retry policy is right for every native VPS workload.
- **Check:** exact SHA from a signed push stays pinned in a retry; rapid pushes do not resolve to the same latest branch tip; redelivery does not create a new deploy.

## Dokploy: separate application settings and deployment concerns

- **Evidence:** [application router](https://github.com/Dokploy/dokploy/blob/148f11ae8a6b157c1e1a510b2e7992bac824c5d7/apps/dokploy/server/api/routers/application.ts) uses protected procedures and service-access checks; [queue sources](https://github.com/Dokploy/dokploy/tree/148f11ae8a6b157c1e1a510b2e7992bac824c5d7/apps/dokploy/server/queues) separate scheduling and concurrency. [License boundaries](https://github.com/Dokploy/dokploy/blob/148f11ae8a6b157c1e1a510b2e7992bac824c5d7/LICENSE.MD) distinguish Apache-2.0 and proprietary parts; only the linked public implementation paths were reviewed.
- **Take:** distinguish an application's desired settings from deployment records, so history and diagnostics survive settings changes.
- **Avoid:** replacing Nginx with Traefik or making a container orchestrator part of the idle VPS baseline just to match a deploy UX.
- **Check:** a failed deployment leaves the prior healthy release or reports the recovery action; the history shows the exact revision and settings used.

## hPanel: screenshot-led UX reference

See the [hPanel screenshot gallery](hpanel-ux.md) for 12 official Hosting Dashboard screens and NovaPanel design notes. This is a product/UX study, not a source review.

## CloudPanel: product UX only

- **Evidence:** the checked [public repository](https://github.com/cloudpanel-io/cloudpanel-ce/tree/ef23b87dc2a9b52ac01a8b1468203fe79828ce6c) provides a README and assets, not an implementation to audit. Its [README](https://github.com/cloudpanel-io/cloudpanel-ce/blob/ef23b87dc2a9b52ac01a8b1468203fe79828ce6c/README.md) describes PHP, static, reverse proxy, Node.js and Python workloads.
- **Take:** surface recognizable workload types and sensible defaults; protect experienced users' ability to review advanced settings.
- **Avoid:** attributing specific security or architectural properties based on marketing. FASTPANEL and hPanel are similarly product/UX references here, not source case studies.
- **Check:** a PHP or static site can be deployed with domain and TLS without SSH; an advanced user can see the chosen runtime and its logs.
