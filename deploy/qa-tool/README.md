# qa-tool deployment

> Host names and IPs here are generic placeholders. Resolve `edge-host`, `db-host`, `app-host`, `10.8.0.x` and the domains through the gitignored `.private/name-map.md` (see `CLAUDE.local.md`) before running anything.

## Overview
Production deployment of qa-automation at **https://qa-tool.mfardiansyah.id**.
Everything private travels over the WireGuard mesh `10.8.0.0/24` (hub: `edge-host`).

| Hop | Host | Address | What |
|---|---|---|---|
| Edge | `edge-host` | 203.0.113.10 / 10.8.0.1 | nginx, TLS (Let's Encrypt lineage `qa-tool-mfardiansyah`), `/etc/nginx/conf.d/qa-tool.conf` |
| App | `app-host` | 10.8.0.9:8140 (default instance), 10.8.0.9:8150 (`personal`, the public domain) | Docker Compose: `dashboard` (nginx + SPA, proxies `/api`, `/health`) and `backend` (Go, :8080 internal) |
| DB | `db-host` | 10.8.0.4:5306 | MySQL 8 `master-compose-ai-mysqldb-master-1`, database `qa_automation`, user `qa_automation` |
| AI | `db-host` | 10.8.0.4:8099 | ai-manager (`POST /v1/chat`, Basic auth), always with `provider: claude-ardi`, `no_fallback` |
| LLM | `app-host` | 10.8.0.9:8106 | ai-claude-cli, ai-manager's `claude-ardi` upstream (`claude-opus-5`). Same host as the app, but it is only ever called *through* ai-manager. **The only LLM path** (MiniMax is dormant) |
| Browser | `app-host` | 10.8.0.9:8141 | playwright-executor: systemd **user** unit, not part of this compose stack. Capped at 2.5 GiB / 60 % CPU. The backend calls it for `/api/jobs/*`. See [../playwright-executor](../playwright-executor/README.md) |

## Interface
- `docker-compose.prod.yml`: the stack. The port is bound to the WG IP only (`QATOOL_BIND_IP`).
- `nginx.dashboard.conf`: the in-container nginx (SPA + reverse proxy to `backend:8080`). It resolves `backend` through Docker's DNS per request (`resolver 127.0.0.11`, a variable `proxy_pass`), so a backend-only restart from the dashboard is reached again even on a new address.
- `nginx-edge.conf`: a mirror of the edge-host vhost. The repo copy is the source of truth for content; the live file must stay byte-identical to it.
- `.env.prod.example`: template for `.env.prod`, which lives only on app-host with mode 600 and is gitignored.
- `deploy.sh [<sha> | --branch <b>]`: pulls the current branch, or checks out `<sha>` to roll back, or returns to branch `<b>` to roll forward. Then it runs `up -d --build` and gates on `database: connected` plus an anonymous `/api/auth/me` returning 401. Every run is appended to `deploys.log`. If an untracked host-local override file exists (`docker-compose.local.yml` for the default instance, or `docker-compose.<instance>.local.yml` when `QATOOL_INSTANCE` is set), `deploy.sh` automatically includes it via `-f` (useful for host-specific overrides such as dual-binding a second interface IP without editing tracked files).

## Invariants
- Never publish container ports on `0.0.0.0`: Docker bypasses ufw. Bind to `10.8.0.9` only.
- Docker must start after `wg0` exists (systemd drop-in `/etc/systemd/system/docker.service.d/after-wg.conf`), or the port bind fails at boot.
- The edge-host edge is shared. Use the prefix `$qatool_` for `map` variables, never set `default_server`, and always run `sudo nginx -t` before `systemctl reload nginx`.
- Secrets live only in `.env.prod` on app-host. Never echo them in logs, commits or chat. `PLAYWRIGHT_EXECUTOR_TOKEN` there must equal `EXECUTOR_TOKEN` in `~/.config/qa-automation/playwright-executor.env`.
- **Product repo pool.** `docker-compose.prod.yml` bind-mounts `<repo>/repos` read-write at `/data/repos` in the backend (the only host path it mounts). The backend image has `git` and `gh`; `GH_TOKEN` (secret, `.env.prod` only) lets it clone and fetch the product repos. Repos on a self-hosted git host need that host in `QA_GIT_HOSTS` and its token in `QA_GIT_TOKEN__<HOST_SLUG>` (both in `.env.prod`, which the backend reads through `env_file`; docs/designs/MONOREPO_AND_GIT_HOSTS.md). Spec merge requests on such a host, if it runs GitLab, also need its write token `QA_GIT_WRITE_TOKEN__<HOST_SLUG>` in `.env.prod` (a Developer access token with `api` and `write_repository`; see docs/designs/GITLAB_MERGE_REQUESTS.md §8 for the GitLab project settings and the live check). Adding or rotating it needs a redeploy, which is a separate approval. Create the table first with `go run -mod=mod ./cmd/databasemigration`. Files the container creates are owned by root; the host executor can read them.
- **Migrate before deploying new backend code.** `cmd/server` never migrates. Run `go run -mod=mod ./cmd/databasemigration` against prod *before* `deploy.sh` whenever `migrations.go` changed. Example: from the impersonation release on, every request reads `active_impersonations`; if that table is missing, every request returns 401 and all users are logged out. New tables are unused by the old code, so migrating first is always safe.
- **GAOS integration.** `GAOS_API_URL` (`https://gaos.mfardiansyah.id/api/v1`) and `GAOS_API_TOKEN` (secret, `.env.prod` only) turn on the per-product "Integrated with GAOS" flag on `/products`; empty means the flag cannot be turned on and nothing is sent. Design: [GAOS_INTEGRATION.md](../../docs/designs/GAOS_INTEGRATION.md). The migration adds five columns to `product_settings`; apply it with `go run -mod=mod ./cmd/databasemigration` before the first start of the new image.
- **AI service account.** `AI_SERVICE_USERNAME` (`ai-service`) and `AI_SERVICE_PASSWORD` (at least 32 random characters) live in `.env.prod`, and the same credentials are in the owner's `~/.config/qa-automation/ai-service.env`. The user is seeded on the first start after they are set. The password is never overwritten afterwards, so rotate it through `POST /api/auth/change-password` while logged in as the service account, then update both files. The account can impersonate any user, Admins included, so treat it as an admin credential.
- `deploy.sh` doesn't touch playwright-executor. When `playwright-executor/` changes, also run `deploy/playwright-executor/install.sh` (use `SKIP_DEPS=1` once the apt deps are installed).
- The backend's cookie auth is enabled **only if the DB connects**. If `/health` shows `"database":"disconnected"`, the API is open. Treat that as an incident.

- **Configuration storage** ([CONFIGURATION_AND_SECRETS.md](../../docs/designs/CONFIGURATION_AND_SECRETS.md)). Settings an Admin saves in the dashboard are AES-256-GCM sealed in `config_values` under `QATOOL_CONFIG_KEY` and set over this env file at every start; the env file stays the fallback.
  - **Enable it** (once per instance): migrate (`config_values`, `config_audit`), then on app-host `umask 077; openssl rand -base64 32` into `QATOOL_CONFIG_KEY=` of that instance's env file (each instance its own key; back it up with the env file), then redeploy. Redeploy playwright-executor (`SKIP_DEPS=1 deploy/playwright-executor/install.sh`) **before** a backend that sends runner envs: an older executor refuses `params.env`.
  - **Apply a saved server setting**: Configuration > Integrations & secrets > Restart to apply. The backend drains (`DrainTimeout`) and exits 0; `restart: unless-stopped` starts the same container again with the env it was created with (an edit of the env file itself still needs `deploy.sh`). Running case runs re-attach to the executor.
  - **Recover from a bad saved value** when the UI is unreachable: from the workstation, `DELETE FROM config_values WHERE scope = 'server' AND k = '<KEY>';` on that instance's schema (credentials piped, never printed), then `docker compose ... restart backend`. The env file value applies again.
  - Product runner envs saved in the app are sent with each case run; without one the executor reads `automation-<prefix>-<id>.env` as before.

## Side Effects
- Writes to MySQL `qa_automation` on db-host.
- AI calls are billed and logged by ai-manager (`caller: qa-automation`), and are visible in ai-manager `/admin/usage/recent`.

## Multiple instances

One checkout can run several independent instances, each with its own env file, database, port and domain:

```bash
QATOOL_INSTANCE=personal deploy/qa-tool/deploy.sh   # uses .env.personal
```

- `QATOOL_INSTANCE=<name>` selects `.env.<name>`, the compose project `qa-automation-<name>`, the images `:<name>` and the log `deploys.<name>.log`. Unset means the default instance (`.env.prod`, `qa-automation`, `:latest`).
- Each instance needs its own `DB_NAME`/`DB_USER`, `QATOOL_PORT`, `DASHBOARD_ORIGIN`, `PLAYWRIGHT_EXECUTOR_TOKEN` (listed in the executor's `EXECUTOR_EXTRA_TOKENS`, named after the instance: `personal:<token>`; the executor then reads that instance's Brain Town settings from `BRAIN_TOWN_URL__PERSONAL`, `BRAIN_TOWN_TOKEN__PERSONAL`, `BRAIN_TOWN_ORG__PERSONAL`, `BRAIN_TOWN_PRODUCT__PERSONAL` and `BRAIN_TOWN_PRODUCTS__PERSONAL` in its own env file; without a URL that instance does not report) and GAOS settings.
- The instances share the one playwright-executor (runs are queued one at a time). An extra instance keeps its repo pool *inside* the executor's pool root: set `QATOOL_REPOS_DIR=../../repos/<name>` and `REPO_POOL_HOST_DIR=<checkout>/repos/<name>`.
- **Executor env files.** The instances share one `EXECUTOR_ENV_DIR`, and product ids collide across their databases (both start at 1), so an extra instance sets `EXECUTOR_ENV_PREFIX=<name>` (`personal` sets `EXECUTOR_ENV_PREFIX=personal`; format `^[a-z][a-z0-9-]{0,20}$`). The backend then asks the executor for `automation-<prefix>-<productId>.env` instead of `automation-<productId>.env` (default instance: unset, unchanged). Create that instance's files under the prefixed name, and key its `BRAIN_TOWN_PRODUCTS__<NAME>` map by `<prefix>-<productId>`, e.g. `BRAIN_TOWN_PRODUCTS__PERSONAL=personal-1=mfardiansyah-id`.
- Each instance gets its own edge vhost and certificate, proxying to its port.

## Verification
- Deploy: `ssh app-host '~/devel/projects/qa-automation-tools/deploy/qa-tool/deploy.sh'`
- Health from WG: `curl -s http://10.8.0.9:8140/health` should show `database: connected`, `ai_provider: ai-manager`, `ai_upstream: claude-ardi`, `ai: ok`, `executor: ok`.
- **Which commit is live:** `curl -s https://qa-tool.mfardiansyah.id/health` → `commit` (and `built_at`); the dashboard sidebar shows `UI <sha>` / `API <sha>` (amber API sha = the two images differ). `deploy.sh` exports `GIT_SHA` (short HEAD, `-dirty` if `ai-backend/` or `dashboard/` has uncommitted tracked changes) and `BUILD_TIME` as compose build args, and its health gate waits until `/health` reports that `GIT_SHA`. A bare `docker compose up --build` without them shows `unknown`.
- Public: `curl -sI https://qa-tool.mfardiansyah.id` returns `200`. `/api/auth/me` returns `401` until you log in.
- AI round trip on app-host: `docker compose -f deploy/qa-tool/docker-compose.prod.yml exec backend wget -qO- localhost:8080/health`
- Logs: `docker compose -f deploy/qa-tool/docker-compose.prod.yml logs -f backend`
- Rollback: `deploy.sh <last OK sha from deploys.log>`; roll forward later with `deploy.sh --branch main`
- Cert renewal: `ssh edge-host 'sudo certbot renew --dry-run --cert-name qa-tool-mfardiansyah'`
