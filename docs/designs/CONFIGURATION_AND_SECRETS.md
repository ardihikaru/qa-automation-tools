# CONFIGURATION_AND_SECRETS: edit server settings and per-product runner env from the dashboard

*   **Author:** ardihikaru (drafted by Claude)
*   **Status:** Rev 2, **implemented**. Approved plan; one zero-context implementation-readiness review round, resolved in section 12. Not deployed; the migration has run only on scratch databases.
*   **Amended 2026-12-16 (PR #159 & #161):** AI gateway connections and ordered tier-pair fallback chains moved to **AI Profiles** (`ai_profiles` table, sealed under `QATOOL_CONFIG_KEY` with scope `ai_profile`, managed live via `/api/settings/ai-profiles` and `AiProfilesSection.tsx` with **no restart required** when switching defaults). The `AI_MANAGER_*` registry keys remain in `config_values` as legacy boot fallbacks used only when `ai_profiles` is empty; `POST /api/config/test/ai` probes the active AI Profile when no candidate `AI_MANAGER_URL` override is submitted; `AI_TRANSLATION_MODEL` defaults to `"standard"` (active profile's standard tier).
*   **Depends on:** [IMPERSONATION_AND_SERVICE_ACCOUNT.md](IMPERSONATION_AND_SERVICE_ACCOUNT.md) (real user vs impersonated session), [CASE_AUTOMATION.md](CASE_AUTOMATION.md) (`case_run`, orphan resume), [PLAYWRIGHT_EXECUTOR.md](PLAYWRIGHT_EXECUTOR.md) (the executor's `env_file`), [MONOREPO_AND_GIT_HOSTS.md](MONOREPO_AND_GIT_HOSTS.md) (`QA_GIT_HOSTS`, `QA_GIT_TOKEN__<SLUG>`), [AI_CONVERSATIONS.md](AI_CONVERSATIONS.md) (the audit table pattern, the typed-confirm dialog).

## 1. Problem

The QA tool's sensitive settings live in gitignored env files on app-host:

*   `deploy/qa-tool/.env.prod` (and one env file per extra instance): GAOS tokens, git tokens, the AI manager key, the MinIO keys, the executor token.
*   The per-product runner env files `~/.config/qa-automation/automation-<prefix>-<id>.env`, read by playwright-executor: target URLs, test accounts and passwords.

Changing any of them needs ssh, a hand edit and a redeploy. The backend reads its configuration once at start (`config.LoadConfig` is a singleton; `repopool` reads `GH_TOKEN` and `QA_GIT_TOKEN__*` from the process env on every git call; `cmd/server/main.go` builds the redaction literal lists from secret values once). The backend container cannot write its env file and has no docker socket.

## 2. Goal and non-goals

**Goal.** A real Admin edits these values in the dashboard. Values are stored **encrypted** in the database. Server settings apply through a **guided restart** that warns, then drains. Per-product runner env changes apply from the **next run**, without a restart.

**Non-goals.**

*   Bootstrap settings stay in the deploy env only: the DB connection, ports, session and cookie settings, `DASHBOARD_ORIGIN`, `CORS_*`, `QATOOL_CONFIG_KEY` itself, `EXECUTOR_ENV_PREFIX`, `REPO_POOL_*` paths and owner, the seed admin and service account passwords, `TASKMGR_NEO4J_*`, and every `AI_PROVIDER`/`AI_MANAGER_PROVIDER`/`AI_MANAGER_NO_FALLBACK`/`MINIMAX_*` setting (the claude-v3 pin is not editable from the UI).
*   No hot reload of server settings. A restart is the only way a server value takes effect.
*   No key rotation UI. `key_id` is stored so a later rotation command can re-seal rows; until then a new key makes old rows unreadable (section 4.4).
*   No editing of the executor's own env (`playwright-executor.env`) or of the staging allow-list.
*   No secret is ever shown again after it is saved: there is no "reveal stored value".

## 3. Decisions

1.  **Encrypted in the DB, key in the env.** New bootstrap variable `QATOOL_CONFIG_KEY`: 32 random bytes, standard base64 (`openssl rand -base64 32`). Each instance has its own key. Unset or invalid: the Integrations & secrets tab is read-only with a banner explaining how to enable it, nothing can be stored, and stored rows are ignored at boot.
2.  **AES-256-GCM with the location as AAD.** Each value is sealed with a fresh 12-byte random nonce; the additional authenticated data is `scope + "|" + key`, so a ciphertext copied to another key or another product fails to open.
3.  **Scope.** `server` for server settings; `product:<id>` for a product's runner env (one row, `k = runner_env`, a sealed JSON document).
4.  **Registry, not free-form.** Only keys listed in the registry (section 5) are accepted, each with a validator. Unknown keys are refused with 404.
5.  **Boot overlay.** At start the server opens the DB, opens every `server` row and `os.Setenv`s it over the deploy env, then reloads the config. Everything downstream (config structs, repopool's env reads, redaction lists, GAOS token checks, the executor client) sees the new values without code changes.
6.  **Apply by restart.** `POST /api/admin/restart` drains like a SIGTERM (refuse new case jobs, let in-flight HTTP finish within `api.DrainTimeout`), then `main` returns (exit status 0). Docker's `restart: unless-stopped` (`deploy/qa-tool/docker-compose.prod.yml`) starts the same container again with the environment it was created with (a host edit of the env file is not re-read; that still needs a redeploy); the overlay supplies the values saved in the app. Running `case_run` jobs re-attach to their executor runs (`ResumeOrphanedJobs` → `submitOrReattach`); other jobs follow the existing orphan rules (section 6.3 lists the costs). The dashboard container's nginx resolves `backend` per request (`resolver 127.0.0.11` and a variable `proxy_pass` in `deploy/qa-tool/nginx.dashboard.conf`), so a backend-only restart that comes back on another address is reached again.
7.  **Runner env without restart.** It is read from the DB at every `case_run` submit and sent to the executor as `params.env`; the host file stays the fallback.
8.  **Who.** Writes, tests and restarts need a **real Admin** (`realAdmin`: role Admin, not impersonated; the Service account acting as itself has role `Service`, never Admin). Reads (`GET /api/config`, the audit, the runner env names) use `canToggleWork` on the **effective** role: Admin or DevOps. So an Admin impersonating a QA user cannot read, and an impersonated Admin or DevOps (the Service account included) can read, never write; impersonated reads are already logged by the auth middleware. Everyone else gets 403.
9.  **Values never come back out of an API.** No API returns a secret value, no log line or audit row holds any value (secret or not), and the test endpoint neither stores nor logs the candidate. This is not a claim that an Admin cannot misuse a secret: see section 9.

## 4. Storage and crypto (`internal/services/configstore`)

### 4.1 Key

*   `configstore.LoadKey(raw string) (*Key, error)`: base64 (standard, padding optional), exactly 32 bytes, else an error naming `QATOOL_CONFIG_KEY` and never the value. Empty = `ErrNoKey`.
*   `Key.ID()`: the first 16 hex characters of SHA-256(`"qatool-config-key-id:" || key`). It identifies the key in rows and in `GET /api/config` without revealing it.

### 4.2 Seal and open

*   `Seal(key, scope, k, plaintext) (nonce, ciphertext, error)` and `Open(key, scope, k, nonce, ciphertext) (plaintext, error)`; AAD = `scope|k`.
*   `Open` fails on a wrong key, a wrong scope or key, a changed nonce or a changed ciphertext (GCM tag). The error never contains plaintext or key material.

### 4.3 Tables (appended to `internal/db/migrations.go`, each with a `-- skip-if:` guard on `information_schema.tables`)

```sql
CREATE TABLE IF NOT EXISTS config_values (
  scope VARCHAR(40) NOT NULL,
  k VARCHAR(80) NOT NULL,
  nonce VARBINARY(12) NOT NULL,
  ciphertext MEDIUMBLOB NOT NULL,
  key_id VARCHAR(16) NOT NULL,
  updated_by VARCHAR(64) NULL,
  updated_by_name VARCHAR(100) NOT NULL DEFAULT '',
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (scope, k)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;

CREATE TABLE IF NOT EXISTS config_audit (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  actor_id VARCHAR(64) NOT NULL,
  actor_name VARCHAR(100) NOT NULL DEFAULT '',
  scope VARCHAR(40) NOT NULL,
  k VARCHAR(80) NOT NULL DEFAULT '',
  action ENUM('set','clear','restart','import') NOT NULL,
  ip VARCHAR(64) NOT NULL DEFAULT '',
  INDEX idx_config_audit_scope (scope, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;
```

`config_audit` is append-only (no route updates or deletes it) and has **no value column**. A runner-env `set` or `import` row names the variables that changed in `k` (comma-joined names, clipped to 80 characters), never their values.

### 4.4 Store

`configstore.Store{DB, Key}`:

*   `Put(ctx, scope, k, value, actor)`: seal, upsert with `key_id`, `updated_by`, `updated_by_name`, `updated_at = UTC_TIMESTAMP(3)`, and the audit row, in one transaction (`db.WithTx`).
*   `Delete(ctx, scope, k, actor)` → whether a row was deleted; audit `clear` in the same transaction when it was.
*   `Get(ctx, scope, k)` → plaintext; `ErrNotFound`; `ErrKeyMismatch` when the row's `key_id` differs from the current key; `ErrUndecryptable` when the tag fails.
*   `List(ctx, scope)` → metadata only: `k`, `key_id`, `updated_by_name`, `updated_at`, `version` (hex of the nonce: it changes on every write). Never a value.
*   `Audit(ctx, scope, limit)` → newest first; `scope = ""` lists all.

A nil `Key` (storage disabled): `Put`/`Delete` return `ErrDisabled` (API 409 `storage_disabled`); `List` and `Audit` still work, so the page shows what is stored.

### 4.5 Boot overlay (`configstore.Overlay`, called from `cmd/server/main.go`)

Order in `main`:

1.  `config.LoadConfig()` (deploy env only), open the DB as today.
2.  Read `QATOOL_CONFIG_KEY` → key or "disabled" (logged by name: `config storage: enabled (key id …)` / `disabled: QATOOL_CONFIG_KEY is not set` / `disabled: QATOOL_CONFIG_KEY is invalid`).
3.  Snapshot the deploy env value of every registry key (`BaseEnv`, used to report the "From deploy env" source after a value is cleared).
4.  If the key is set: for every `server` row whose key is accepted by the registry (fixed keys plus any `QA_GIT_TOKEN__[A-Z0-9_]+`), open it and `os.Setenv(k, value)`. A row that fails (`ErrKeyMismatch`, `ErrUndecryptable`) is skipped, logged as `config storage: <KEY> not applied (<reason>)`, and the deploy env value stays in effect. The overlay is a pure function of (rows, key, setenv) so it is unit tested without a DB.
5.  Record the boot state: `boot_id` (16 random hex characters), `booted_at`, the snapshot `version` of every `server` row seen at boot, and the keys that failed.
6.  `config.ClearCache()`, `config.LoadConfig()` again, then wire everything as today (`ai.NewFromConfig` moves after this step).

Without a DB the overlay is skipped and the page reports `storage_enabled: false` with reason "database not connected". When `config_values` does not exist yet (the migration has not run), reading it fails: the error is logged in one line, nothing is applied, and the server starts normally.

The new order in `main` is: `LoadConfig` → DB connect → `configstore.Boot` (overlay) → `config.ClearCache` + `LoadConfig` (reassign `cfg`) → `ai.NewFromConfig` → recorder, learning and skills services → `NewRouter` → `SetConfigStore` → everything else as today. `QATOOL_CONFIG_KEY` joins both redaction literal lists (case automation and the conversation screen).

**Recovery when a saved value breaks the app** (for example a wrong executor URL): clear the key in the UI and restart; if the UI is unreachable, delete the row from the workstation and restart the backend container: `DELETE FROM config_values WHERE scope = 'server' AND k = '<KEY>'` (the deploy env value applies again). `deploy/qa-tool/README.md` carries this step.

**Pending changes.** A `server` key is *pending* when its current row `version` differs from the boot snapshot (set, replaced or cleared since boot). `GET /api/config` computes this per request from `List`. A key that failed at boot is reported with `error` and is not pending unless it changed since.

## 5. Registry (`internal/services/configstore/registry.go`)

Each entry: `Key`, `Group`, `Label`, `Help`, `Secret bool`, `AllowEmpty bool`, `Validate func(string) error`, `Placeholder`. Every entry applies on restart. Values are trimmed of surrounding whitespace; the maximum length is 4096 bytes; a value with any control character (newline included) is refused. Every URL validator refuses userinfo, a query and a fragment.

**Empty values.** Only keys marked *empty ok* below accept an empty value; for all of them the code default is already empty (`getEnvString` treats an empty variable as unset; `AI_TRANSLATION_MODEL` is read with `getEnvStringAllowEmpty`, so an empty stored value turns translation off). **Clear** deletes the row: the deploy env value applies after the restart, or the code default when the deploy env has none (the page then shows *Not set*). There is no way to switch a deploy env value off from the UI other than storing a different value.

| Group | Key | Secret | Validator |
|---|---|---|---|
| `gaos` GAOS | `GAOS_API_URL` | no | http(s) URL; plain http only to a loopback or private IP (as `gaossync.ValidateConfig`) |
| | `GAOS_API_TOKEN` | yes | starts with `gaos_`, at least 37 characters, no space; must differ from the other two tokens |
| | `GAOS_WEB_URL` | no | http(s) URL; empty ok |
| | `GAOS_INBOUND_TOKEN` | yes | starts with `gaos_`, at least 37 characters, no space; must differ from the configured `GAOS_API_TOKEN` and `RESULTS_INGEST_TOKEN` (the boot rule in `main.go`, checked at save time) |
| | `RESULTS_INGEST_TOKEN` | yes | at least 32 characters, no whitespace; must differ from both GAOS tokens |
| | `QA_SPEC_AUTO_MERGE` | no | `on` or `off` |
| `git` Git hosts | `GH_TOKEN` | yes | at least 20 characters, no whitespace |
| | `QA_GIT_HOSTS` | no | comma-separated plain hostnames (`repopool.ParseGitHosts` returns no invalid entry); empty ok |
| | `QA_GIT_TOKEN__<SLUG>` | yes | one per host of the *configured* `QA_GIT_HOSTS` (stored value, else deploy env), name from `repopool.TokenEnvName`; at least 8 characters, no whitespace |
| | `QA_GIT_WRITE_TOKEN__<SLUG>` | — | **not in the config store** (deploy env `.env.prod` only, [GITLAB_MERGE_REQUESTS.md](GITLAB_MERGE_REQUESTS.md) G8): the write token of a GitLab host; the registry pattern `^QA_GIT_TOKEN__…` does not match it, so the store ignores it. It is masked like the read token (`repopool.TokenValues`) |
| | `REPO_POOL_ALLOWED_OWNERS` | no | comma-separated GitHub owners `^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`; empty ok |
| `ai` AI manager | `AI_MANAGER_URL` | no | http(s) URL |
| | `AI_MANAGER_LOGIN_ID` | no | 1–100 printable characters |
| | `AI_MANAGER_SECRET_KEY` | yes | at least 8 characters |
| | `AI_MANAGER_MODEL` | no | `^[A-Za-z0-9._:/-]{0,100}$`; empty ok (claude-v3's default) |
| | `AI_TRANSLATION_MODEL` | no | same pattern; empty ok (turns translation off) |
| `executor` Playwright executor | `PLAYWRIGHT_EXECUTOR_URL` | no | http(s) URL |
| | `PLAYWRIGHT_EXECUTOR_TOKEN` | yes | at least 16 characters, no whitespace |
| `objectstore` Object store | `MINIO_ENDPOINT` | no | `host:port`, no scheme, path or space |
| | `MINIO_ACCESS_KEY` | yes | at least 3 characters |
| | `MINIO_SECRET_KEY` | yes | at least 8 characters |
| | `MINIO_BUCKET` | no | `^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$` |

Cross-field rules stay where they are today (boot-time checks in `main.go`, e.g. the inbound token must differ from the API token); the page shows the resulting status per group.

A token key for a host that is no longer in `QA_GIT_HOSTS` is still applied at boot (harmless: `repopool` only reads tokens of listed hosts) and is listed under the Git card as "host no longer listed" with a Clear action.

## 6. Server API (`internal/api/config_admin.go`)

All routes are dispatched from `dispatchAuthenticated`, so they need a session. None is added to the auth allow-list.

| Route | Who | Answer |
|---|---|---|
| `GET /api/config` | Admin, DevOps | see 6.1 |
| `PUT /api/config/{key}` `{value}` | real Admin | 200 the whole `GET /api/config` answer (a change to `QA_GIT_HOSTS` changes the key list); 400 `invalid` with `error` (validator message, never the value); 404 `unknown_key`; 409 `storage_disabled` |
| `DELETE /api/config/{key}` | real Admin | 200 the whole `GET /api/config` answer (idempotent; audit only when a row was deleted); also accepts a token of a host no longer listed |
| `POST /api/config/test/{group}` `{values: {KEY: candidate}, host?}` | real Admin | 200 `{ok, message}`; see 6.2 |
| `GET /api/config/audit?scope=&limit=` | Admin, DevOps | `{entries: [{at, actor_name, scope, k, action, ip}]}`; `scope` = `server`, `product:<id>` or empty for all; limit ≤ 200 |
| `GET /api/admin/restart/preview` | real Admin | `{boot_id, pending: [{key, label}], active_jobs: [{id, type, product_id, case_code, status, started_at}]}` |
| `POST /api/admin/restart` `{confirm: "restart", force?: bool}` | real Admin | 202 `{boot_id, active_jobs}`; 400 without the confirm word; 409 `nothing_pending` unless `force`; 409 `restarting` when one is under way; 503 `unavailable` when the process has no restart hook |

Error bodies are `{error, code}` (`writeCodedError`).

### 6.1 `GET /api/config`

```json
{
  "storage_enabled": true, "storage_reason": "", "key_id": "1a2b3c4d5e6f7a8b",
  "boot_id": "…", "booted_at": "…", "pending_restart": 2, "can_edit": true, "read_only_reason": "",
  "groups": [{ "id": "gaos", "label": "GAOS", "status": "configured",
    "keys": [{ "key": "GAOS_API_TOKEN", "label": "…", "help": "…", "secret": true, "allow_empty": false,
      "placeholder": "gaos_…", "source": "app", "set": true, "length_class": "long",
      "value": null, "updated_by": "admin", "updated_at": "…", "pending": true, "error": "" }]}]
}
```

*   `source`: `app` (a row exists), `env` (no row, the deploy env has a non-empty value) or `unset`.
*   Non-secret keys carry `value`: the stored value when `source = app` (it may be pending), else the deploy env value. A deploy env value that fails its own validator (e.g. a URL with userinfo) is **not** echoed: `value` is null and `error` names the rule. Secret keys never carry `value`; they carry `set` and `length_class` (`short` < 16, `medium` < 40, `long`). The length class reveals only a coarse length bucket to Admin and DevOps; this is accepted (it helps spot a truncated paste).
*   `status` per group: `gaos` = `configured`/`not_configured` (`gaossync.Syncer.Configured`); `git` = `N hosts` text; `ai` = the AI health string; `executor` = the executor health string; `objectstore` = `configured`/`not_configured`. Each is the running state, so it reflects the last restart.
*   `can_edit` = real Admin and storage enabled; `read_only_reason` says why not (`impersonating`, `role`, `storage_disabled`).

### 6.2 Test endpoint

Never stores, never logs the candidate or the answer body, 10 s timeout, result only. Candidate values must be keys of the group and pass their validators (400 `invalid` otherwise). Keys not given fall back to the configured value (stored, else deploy env).

**Stored credentials only go to the configured URL.** For every group that sends a credential (`gaos`, `executor`), a candidate URL that differs from the configured URL is refused with **400 `token_required`** unless the request also carries a candidate credential. Groups:

*   `gaos`: `GET {GAOS_API_URL}/products` with `GAOS_API_TOKEN` (`gaossync.Probe`); `ok` on 200, the existing hint on 401/403.
*   `git`: `host` names `github.com` or a configured host. The token (`GH_TOKEN` or `QA_GIT_TOKEN__<SLUG>`) is passed only in the child env of `git ls-remote --heads <url>` (`repopool.ProbeToken`), where `<url>` is the first https product repo URL whose own host is `host` (so a host added since the last start can be tested). No such repo: `ok: false`, "no product repository on this host to test against". Limitation stated in the UI: a **public** repository can be read without a valid token, so a pass proves reachability, and proves the token only for a private repository.
*   `ai`: `GET {AI_MANAGER_URL}/v1/health` (unauthenticated; reachability only, the message says the login id and key are checked on the first real call).
*   `executor`: `GET {PLAYWRIGHT_EXECUTOR_URL}/v1/runs/qa-config-probe` with the bearer `PLAYWRIGHT_EXECUTOR_TOKEN`: 404 = token accepted, 401 = refused.
*   `objectstore`: 400 `not_testable`.

### 6.3 Restart

`Router.SetRestartHook(func())`. `main` passes a function that does a non-blocking send on a channel of capacity 1; the main select wakes and runs the existing graceful path (`BeginDrain`, `srv.Shutdown` within `DrainTimeout`, `stopServer`), then `main` returns (exit 0, deferred closes run). `POST /api/admin/restart` audits `restart` (scope `server`), writes the 202, flushes, then calls the hook from a goroutine after 200 ms so the answer reaches the browser. An atomic flag refuses a second restart (409 `restarting`). Tests inject a hook that records the call. Outside Docker (a developer's `go run`), the process simply exits and does not come back; the dialog's timeout message covers it.

**What a restart costs running jobs** (shown in the dialog): each restart uses one of a job's two automatic orphan retries (`maxOrphanRetries`); a running `case_run` re-attaches to its executor run; a running `case_create` restarts from its prepare step (or resumes at publish when already approved) and is not re-attached, while its old executor run, if any, keeps the executor's single slot until it ends; other job types are marked failed.

## 7. Per-product runner env

### 7.1 Backend

Routes under `/api/products/{id}/runner-env` (`internal/api/runner_env.go`):

| Route | Who | Behaviour |
|---|---|---|
| `GET` | Admin, DevOps | `{stored, storage_enabled, can_edit, updated_by, updated_at, error, vars: [{name, secret, set, value?}]}`; secret rows never carry `value` |
| `PUT` `{vars: [{name, secret, value?}]}` | real Admin | Replaces the whole set. `value` absent (`null`) keeps the stored value of that name; refused with 400 when there is no readable stored value, and refused with 400 when the stored variable was secret and the row now says `secret: false` (a secret is never turned into a value the API returns without a new value). An empty `vars` deletes the row (back to the host file). Audit `set` (or `clear` for empty). Two Admins editing at once: last write wins, both audited |
| `POST …/import` `{text, mode: "merge"\|"replace"}` | real Admin | Parses `KEY=value` lines with the executor's dotenv rules (`export`, quotes, multi-line quoted values, `\n` expansion in double quotes, ` #` comments); names matching `PASSWORD|PASSWD|PASS|PWD|TOKEN|SECRET|KEY|CREDENTIAL|PRIVATE|AUTH` (case-insensitive) are marked secret; on a merge a variable that was secret stays secret; merges into (or replaces) the stored set; audit `import`. Answer = the GET view plus `imported: [names]` and `bad_lines: [numbers]` (never their text) |

Validation (backend and executor): name `^[A-Za-z_][A-Za-z0-9_]{0,99}$` and not starting with `__`, at most 100 variables, each value at most 4 KiB, all values together at most 32 KiB (UTF-8 bytes on both sides: Go `len`, Node `Buffer.byteLength`), no duplicate names, no control character other than a line break (the executor's redaction turns control characters into spaces before matching, so a value with a tab would not be masked), the JSON encoding of the map at most 48 KiB (so the executor's 64 KiB body limit always holds even with `json.Marshal`'s HTML escaping), and the reserved names refused: `PATH`, `HOME`, `NODE_OPTIONS`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, `PLAYWRIGHT_JSON_OUTPUT_NAME`, `VENDOR_E2E_RUN`, `TEST_ENV`, `QA_NAV_OUTPUT` and any `BRAIN_TOWN_*`. Messages name variables, never values. A secret shorter than 4 characters is not masked by the executor's redaction (`MIN_SECRET_LEN`), as for an env file today.

Deleting a product deletes its `product:<id>` row.

Stored as one sealed JSON document `{"vars":[{"name","value","secret"}]}` under `scope = product:<id>`, `k = runner_env`.

**At submit time.** `Router.withRunnerEnv(ctx, productID, params, warn)` adds `params["env"]` (a `map[string]string`) when the product has a stored, readable runner env. It is called on **both** submit paths: `runExecutorJob` (a `case_run` job, including its retry after a restart; the product id is read with `intFrom`, as it is a float64 after a resume; `warn` writes a job event) and `executorRunner.RunCase` (the runs inside a `case_create`; `warn` goes through its `emit`). The env is **never** written into `job_runs.payload`: it is added to the executor params only, after `caseRunParams`. When the row exists but cannot be opened (no key, other key, tampered), the job gets a `warn` event "the runner env stored in the app could not be read; using the host env file" and the file is used. `env_file` is always sent (the executor's Brain Town product mapping and the fallback use it).

### 7.2 Executor (`playwright-executor`)

*   `runEnv.ts` (new): `parseRunEnv` applies the rules above; `runEnvSecretSources` lists each value and, for a multi-line value, each of its lines, because redaction works line by line.
*   `validate.ts`: `env` joins `CASE_KEYS`. With `env`, `env_file` must still match `ENV_FILE_RE` but need not exist in `EXECUTOR_ENV_DIR`.
*   `runs/caseRun.ts`: with `params.env` the file is not read; `checkEnvHosts` applies to the map exactly as to a file; every value (and line) goes through `secretValues`, so the existing redaction masks it in every event and the tail. The `validate` event says "env the app's runner env (N variables)" instead of the file name.
*   `server.ts`: `GET /v1/runs/{id}` returns the run through `publicRun`, without `params.env`; the `run queued` log line logs only the case code. The 64 KiB body limit stays (48 KiB of encoded env fits).
*   An older executor refuses `env` as an unknown param, so the executor is redeployed before the backend (section 10).

## 8. Dashboard

### 8.1 `/settings` ("Configuration")

Tabbed with the ARIA tablist pattern of `HistoryView`, the tab kept in `?tab=` (`overview` default, `integrations`, `history`):

*   **Overview**: today's read-only cards (AI, Services, Timezone, How it works).
*   **Integrations & secrets**: section 8.2. Visible to Admin and DevOps; other roles see the Overview only (the tab is hidden).
*   **History**: the `config_audit` list (time in the system timezone, actor, scope, key, action, IP), with a scope filter (All / Server / a product). Admin and DevOps only, like the Integrations tab; for other roles `?tab=integrations` and `?tab=history` fall back to Overview.

### 8.2 Integrations & secrets

*   **Banners**: storage disabled ("Configuration storage is off. Set `QATOOL_CONFIG_KEY` in the deploy env file (generate it with `openssl rand -base64 32`) and redeploy."); impersonating ("You are viewing as another user. Stop impersonating to edit configuration."); DevOps ("Read-only: only an Admin can change configuration.").
*   **Restart bar**: sticky at the top of the tab while `pending_restart > 0`, `role="status"`: "2 changes are saved but not applied yet" and **Restart to apply** (real Admin only).
*   **Cards**, one per group, header with the group label and its status badge.
*   **Field row**: label, help, source badge (**Set in app** / **From deploy env** / **Not set**) with "updated by X · 2 h ago", **Pending restart** badge, error text when the row failed at boot.
    *   Secret: "•••••••• set (long)" with **Replace** and **Clear**. Replace opens an inline password input (`autocomplete="new-password"`, `spellCheck=false`) with a show/hide toggle (only for what is being typed), **Save**, **Cancel** and, for groups with a test, **Test** (shows the result inline, `aria-live="polite"`). The typed value is dropped from state after save or cancel.
    *   Non-secret: an inline input with Save (disabled until the value differs and is valid) and Reset to the deploy value (= Clear) when `source = app`.
    *   Inline validation mirrors the registry (the server stays the authority); errors are under the field with `role="alert"` and `aria-describedby`. Success = toast.
*   **Git hosts card**: `QA_GIT_HOSTS` edited as a list (add host / remove host chips, validated as hostnames), then one token row per host; token rows of hosts that are no longer listed are shown separately with Clear.
*   **Clear** asks for confirmation in a small `Modal` ("Use the deploy env value again after the next restart?").
*   **Unsaved changes**: while any row has an unsaved edit, `beforeunload` prompts, and a capture-phase click handler on in-app links asks `window.confirm` before leaving (the app uses `BrowserRouter`, not a data router, so `useBlocker` is not available). Switching tabs inside the page asks too. Known gap: the browser's Back and Forward buttons inside the app are not intercepted.
*   **Loading**: skeleton cards. **Error**: an error panel with Retry.

### 8.3 Restart dialog (`RestartDialog`, modelled on `PruneDialog`)

1.  Loads `GET /api/admin/restart/preview`: pending keys (labels), active jobs (type, product, case, started). Amber note with the costs of section 6.3: "Running case runs re-attach after the restart. A running case creation restarts from its first step. Each restart uses one of a job's two automatic retries; other running jobs are marked failed."
2.  Type `restart` to confirm; the button is `btn-danger`, disabled until the word matches. Focus starts in the input.
3.  On 202 the dialog becomes a progress view with three steps, **Draining → Restarting → Back online**, announced through `aria-live`. It polls every 2 s: `GET /health` and `GET /api/config`. "Restarting" begins at the first failed poll or after the drain window; "Back online" when `boot_id` differs from the one in the 202 and `/health` says `database: connected`. Then a success toast, the page reloads its data and the bar clears. After 120 s without success: "Still restarting. Check the host (deploy notes: deploy/qa-tool/README.md)." with Keep waiting / Close. The dialog cannot be closed by Escape during Draining and Restarting.

### 8.4 Product detail: Runner environment card

Next to `GaosCard`, visible to Admin and DevOps:

*   A table of name / value / secret rows. Secret rows show "•••••• set" with Replace; non-secret values are inputs; each row has Remove; **Add variable** appends a row. Save (disabled until dirty and valid) sends the whole set.
*   **Import from .env**: a textarea and Merge / Replace; a preview line lists the names found and which will be secret before sending.
*   Notes: "Applies to the next run. No restart needed." When nothing is stored: "Not set in the app: runs use the host env file `automation-…env`."
*   The same unsaved-changes guard as 8.2.

### 8.5 Shared pieces

`SecretField` (masked input, reveal toggle, labels), `SourceBadge`, `useUnsavedChangesGuard(dirty)`, all in `src/components/` or `src/views/settings/`. Icons from `lucide-react` (`KeyRound`, `RotateCw`, `Eye`, `EyeOff`). Tailwind classes from `index.css` (`card`, `btn`, `badge`).

## 9. Threat notes

*   **DB dump alone** reveals no value: every value is AES-256-GCM sealed under a key that lives only in the env file on app-host. The DB holds key names, timestamps, actors and the key id.
*   **Swapping ciphertexts** between keys or products fails (AAD = scope|key).
*   **Env file alone** gives the key but not the values; both are needed, as today the env file alone gives the values.
*   **A real Admin can redirect an integration, and the stored secret follows it.** No API returns a secret, but a real Admin who sets `PLAYWRIGHT_EXECUTOR_URL`, `AI_MANAGER_URL` or `GAOS_API_URL` to a host they control and restarts makes normal operation send the stored executor token (and every product's runner env), the AI manager secret or the GAOS token there. **This is accepted**, not prevented: the Admin role is trusted with the instance (it already changes products, repos and GAOS links), the change needs a restart that is typed-confirmed, and both the change and the restart are audited with actor and IP. Impersonated sessions, the Service account and DevOps cannot write.
*   **Exfiltration through a test** (without a restart): blocked. The test endpoint refuses a candidate URL that differs from the configured one unless the credential is also a candidate in the same request (400 `token_required`, section 6.2).
*   **Logs**: values are never logged; the overlay logs key names; validator messages name the rule, not the value.
*   **Runner env** travels to the executor over the existing token-authenticated WireGuard link, is never stored in `job_runs`, never returned by the executor's GET, and is masked in events like a file's values.
*   **Restart abuse**: real Admin only, typed confirm, audited, refused when nothing is pending unless forced, one at a time.

## 10. Rollout

1.  Merge the PR (tests green).
2.  Migrate each instance's DB from the workstation (`go run -mod=mod ./cmd/databasemigration`, env piped, nothing printed). The new tables are empty; nothing changes until a key is set.
3.  Generate a `QATOOL_CONFIG_KEY` on app-host into each instance's env file (`umask 077; openssl rand -base64 32`), one key per instance. Back the key up with the env file: losing it makes stored values unreadable (the deploy env values then apply).
4.  Redeploy playwright-executor (`SKIP_DEPS=1 deploy/playwright-executor/install.sh`) **before** the backend: the old executor refuses `params.env`.
5.  Redeploy the instances.
6.  Smoke: set a harmless non-secret, restart from the UI, check the bar clears and `boot_id` changes; import one product's runner env, run one case, confirm it passes with the DB env; leave the host file as the fallback.

Rollback: redeploy the previous image. The tables stay and are ignored; the deploy env applies again.

## 11. Testing

*   `configstore`: seal/open round trip; wrong AAD, wrong key and tampered nonce/ciphertext fail; key parsing; overlay order (an app value beats the env, a failed row keeps the env, unknown keys ignored); registry validators and the generated host token keys; DB store Put/Get/Delete/List/Audit (needs `QA_TEST_MYSQL_DSN`).
*   `config_admin`: role gating (impersonating Admin = 403 on writes, Service = 403, DevOps read-only, QA 403 on read); no secret value in any response body (search the JSON); audit rows hold no value; restart 409 when nothing is pending, 202 and hook called, drain flag set; test endpoint refuses a stored token with a candidate URL.
*   Runner env: import parsing and secret auto-flag; PUT keep-on-null; `params.env` added on both submit paths and never in the stored payload.
*   Executor: `env` validated (names, sizes, reserved), host-checked, its values redacted in events, the file not read when `env` is present, `env` absent from `GET /v1/runs/{id}`.
*   Dashboard: `npx tsc --noEmit`, `npm run lint`, `npm run build`.
*   E2E `this-qa-automation-system-playwright/tests/dashboard/configuration.spec.ts` (skips without admin env vars): set and clear a non-secret, a secret is masked and never in the page or network responses, the restart dialog lists pending changes. The restart itself stays manual.

## 12. Review notes

One zero-context implementation-readiness review of Rev 1 (7 major, 15 minor). Resolutions folded into Rev 2:

| Finding | Resolution |
|---|---|
| A stored secret could be shown again by flipping it to non-secret | PUT refuses it without a new value; a merge import keeps the secret flag (7.1) |
| 32 KiB of env may not fit the executor's 64 KiB body after JSON escaping; bytes vs UTF-16 | Encoded-size cap 48 KiB, UTF-8 bytes on both sides, control characters refused (7.1) |
| The dashboard nginx resolves `backend` once; a backend-only restart could leave it stale | `resolver 127.0.0.11` and a variable `proxy_pass` (decision 6) |
| "An Admin can never read a secret back" was false after a URL change and restart | Stated plainly as accepted risk (section 9) |
| Test endpoint fallback contradicted the exfiltration rule | Rule and 400 `token_required` written into 6.2, for `gaos` and `executor` |
| URL values with userinfo could leak through GET | Validators refuse userinfo/query/fragment; a deploy value failing its rule is not echoed (5, 6.1) |
| Read access while impersonating was ambiguous | Effective role via `canToggleWork`; Service may read when impersonating Admin/DevOps, never write (decision 8) |
| Boot order, redaction of the key, warn path, error texts, control characters in values, git test with public repos, executor token test, cross-field token rules, restart costs, hook channel, missing table, empty values, runner env edge cases, Back/Forward gap, env reuse wording | Each written into the section it belongs to (4.5, 5, 6.2, 6.3, 7.1, 7.2, 8.2, 8.3, decision 6) |
| Concurrency of two Admins editing one runner env | Last write wins, both audited (7.1); no version check in this release |

## Target files

*   `ai-backend/internal/services/configstore/` (new: `crypto.go`, `registry.go`, `store.go`, `overlay.go`, tests, `README.md`)
*   `ai-backend/internal/db/migrations.go`
*   `ai-backend/cmd/server/main.go`
*   `ai-backend/internal/api/config_admin.go`, `runner_env.go` (new) and tests; `router.go`, `products.go`, `jobs_executor.go`, `case_automation.go`, `README.md`
*   `ai-backend/internal/services/repopool/` (`ProbeToken`), `ai-backend/internal/services/gaossync/` (`Probe`)
*   `ai-backend/.env.example`, `deploy/qa-tool/.env.prod.example`, `deploy/qa-tool/README.md`, `deploy/qa-tool/nginx.dashboard.conf`, `ai-backend/internal/config/README.md` (if present)
*   `playwright-executor/src/{validate,types,server}.ts`, `src/runs/caseRun.ts`, `src/runEnv.ts` (new), tests, `README.md`
*   `dashboard/src/views/SettingsView.tsx`, `dashboard/src/views/settings/*` (new), `dashboard/src/components/SecretField.tsx`, `dashboard/src/views/products/{ProductDetail,RunnerEnvCard}.tsx`
*   `this-qa-automation-system-playwright/tests/dashboard/configuration.spec.ts`
*   `docs/designs/SITEMAP.md`
