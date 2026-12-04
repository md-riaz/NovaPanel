# hPanel screenshot gallery: UX patterns for NovaPanel

Reviewed 2026-12-04. These are genuine screenshots from Hostinger's public Help Center (formerly hPanel), not mockups and not captures of a customer account. They show managed web/cloud hosting flows, not how Hostinger configures a VPS. All original screenshots belong to Hostinger and are linked from its public documentation, not copied to this repository. Each figure links to the full-size image; the guide is the fallback if an image moves.

**Design takeaway:** start with the user's goal. Keep a clear site identity and one primary action in view; disclose runtime/database knobs only when needed. Make background work visible and recoverable. These are design observations, not evidence of measured user preference.

## 1. Websites list

[![Hostinger hPanel: Websites list](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_13-24.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_13-24.png)

Site previews, domains and workload type make each site easy to recognize. Common actions appear near the site.

**NovaPanel:** Keep one Manage action per site. Show domain, type and health in every row; show shortcuts without making hover the only way to reach them.

[Hostinger guide](https://www.hostinger.com/support/6501982-how-to-use-the-websites-section-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_13-24.png)

## 2. Site overview

[![Hostinger hPanel: Site overview](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/12/2026-12-03_09-47.jpeg)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/12/2026-12-03_09-47.jpeg)

The dashboard keeps the selected website in view and separates health, quick actions and next steps.

**NovaPanel:** Start with site identity, domain/TLS, latest deploy and the most useful next action. Keep diagnostic details one click away.

[Hostinger guide](https://www.hostinger.com/support/6627955-how-to-use-the-hosting-dashboard-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/12/2026-12-03_09-47.jpeg)

## 3. Create site by workload

[![Hostinger hPanel: Create site by workload](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_14-30.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_14-30.png)

The menu asks what users want to run, not what daemon they want to install.

**NovaPanel:** Offer Static/HTML, PHP, WordPress and supported app recipes by name. Open a short form for the chosen recipe, not a hosting-plan selector.

[Hostinger guide](https://www.hostinger.com/support/1583214-how-to-add-a-website-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-28_14-30.png)

## 4. Connect a domain

[![Hostinger hPanel: Connect a domain](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-15.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-15.png)

The form allows a user to choose a domain or continue with a temporary one.

**NovaPanel:** Offer preview before DNS cutover only when the VPS can provide a safe preview URL. Show exact DNS guidance and the current verification state.

[Hostinger guide](https://www.hostinger.com/support/1583214-how-to-add-a-website-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-15.png)

## 5. WordPress basics

[![Hostinger hPanel: WordPress basics](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/325b5bb4-3a5e-4719-b17c-c89aab791ad6.jpg)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/325b5bb4-3a5e-4719-b17c-c89aab791ad6.jpg)

The initial form focuses on site and admin details; database and path settings are not front and center.

**NovaPanel:** Default to site-isolated DB and runtime settings. Ask only for what the user needs to decide.

[Hostinger guide](https://www.hostinger.com/support/3220304-how-to-install-wordpress-using-auto-installer-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/325b5bb4-3a5e-4719-b17c-c89aab791ad6.jpg)

## 6. WordPress advanced settings

[![Hostinger hPanel: WordPress advanced settings](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/9a37089e-9457-45cc-926b-20b2f0f64886.jpg)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/9a37089e-9457-45cc-926b-20b2f0f64886.jpg)

The expanded section reveals installation-path and database choices.

**NovaPanel:** Allow path, existing database and runtime overrides under Advanced; make defaults explicit and never echo secrets.

[Hostinger guide](https://www.hostinger.com/support/3220304-how-to-install-wordpress-using-auto-installer-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2019/08/9a37089e-9457-45cc-926b-20b2f0f64886.jpg)

## 7. Choose a Git repository

[![Hostinger hPanel: Choose a Git repository](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-19.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-19.png)

The import form makes the source searchable after provider connection.

**NovaPanel:** Let users choose repo and branch, with explicit auto-deploy opt-in and concise requested-access wording.

[Hostinger guide](https://www.hostinger.com/support/how-to-deploy-a-nodejs-website-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-19.png)

## 8. Review and deploy

[![Hostinger hPanel: Review and deploy](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-18.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-18.png)

A summary exposes the domain, repository and detected build settings before deployment.

**NovaPanel:** Show what will run and where, with inline edit links. Keep settings visible but out of the path when defaults fit.

[Hostinger guide](https://www.hostinger.com/support/how-to-deploy-a-nodejs-website-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-27_14-18.png)

## 9. Failed deploy and recovery

[![Hostinger hPanel: Failed deploy and recovery](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/01/Screenshot-2026-01-07-at-15.57.15-scaled.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/01/Screenshot-2026-01-07-at-15.57.15-scaled.png)

Deployment details show the failed state next to build logs and a redeploy action.

**NovaPanel:** Show failing stage, redacted logs and relevant retry guidance. Make it clear whether the previous healthy release is still serving.

[Hostinger guide](https://www.hostinger.com/support/how-to-troubleshoot-a-failed-node-js-deployment-using-build-logs/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/01/Screenshot-2026-01-07-at-15.57.15-scaled.png)

## 10. TLS certificate status

[![Hostinger hPanel: TLS certificate status](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-16_09-59.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-16_09-59.png)

The SSL list puts the domain and its active state side by side.

**NovaPanel:** Default to automatic issuance. Distinguish waiting for DNS, issuing, active and failed; show the next useful action and actual renewal/expiry details.

[Hostinger guide](https://www.hostinger.com/support/1583258-how-to-install-lifetime-ssl-at-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/10/2026-10-16_09-59.png)

## 11. Restore history

[![Hostinger hPanel: Restore history](https://www.hostinger.com/support/wp-content/uploads/sites/55/2020/07/7c817ace-98fd-4b06-a10b-8adf6f54d254.jpg)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2020/07/7c817ace-98fd-4b06-a10b-8adf6f54d254.jpg)

The history shows which backup was restored and its resulting status.

**NovaPanel:** Ask for scope and snapshot before confirmation; keep the restore running in the background and preserve a durable history.

[Hostinger guide](https://www.hostinger.com/support/4283700-how-to-restore-backups-at-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2020/07/7c817ace-98fd-4b06-a10b-8adf6f54d254.jpg)

## 12. Site-scoped file browser

[![Hostinger hPanel: Site-scoped file browser](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-10_08-31.png)](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-10_08-31.png)

The file path and common actions are visible without leaving the site context.

**NovaPanel:** Keep browsing scoped to the selected site. Separate browsing, editing and applying changes; do not expose a root terminal.

[Hostinger guide](https://www.hostinger.com/support/4548688-basic-actions-in-the-file-manager-in-hostinger/) · [Full-size screenshot](https://www.hostinger.com/support/wp-content/uploads/sites/55/2026/11/2026-11-10_08-31.png)

## First-slice usability checks

- At mobile width, choose a site and find its files, TLS status and latest job without hover.
- Create a static or PHP site without SSH or choosing a web-server engine; advanced changes do not discard entered data.
- Know whether DNS or TLS needs attention, and what to do next, from the site overview.
- From a failed job, identify the stage and get to logs or a safe retry in one action. Leaving the page must not lose the result.
- Keep billing, upsells, AI prompts and provider-specific labels outside NovaPanel's default site workflow.
