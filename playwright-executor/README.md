# playwright-executor

## Overview

A small Node/TypeScript HTTP service that runs the Playwright jobs of qa-automation. There are two run types: `case_run`, a product's automation spec executed in its repo-pool clone against the staging hosts its env file allows, and `case_check`, static checks (type check, lint, format, catalog) of files in such a clone. ai-backend submits runs and polls for results. The executor makes no LLM calls and no calls back to the backend.

It runs on app-host (`10.8.0.9:8141`) as a **systemd user unit**, with Node provided by **mise**. A kernel cgroup caps it at **2.5 GiB RAM** and **60 % of all CPUs**. See [deploy/playwright-executor](../deploy/playwright-executor/README.md).

The former `qa_run` (exploration) and `docs_generate` (flow recording) run types, together with `playwright-qa/` and `playwright-docs/`, were removed in the legacy cleanup.

```
dashboard ──POST case run──▶ ai-backend ──POST /v1/runs──▶ playwright-executor ──npx playwright test──▶ staging
                                 ▲    └──GET /v1/runs/:id (poll 2 s)──┘
                                 └─ report → case results (+ GAOS push)
```

## Interface

### HTTP API

Every route except `/health` requires `Authorization: Bearer <token>`, where the token is `EXECUTOR_TOKEN` or one of `EXECUTOR_EXTRA_TOKENS`, compared in constant time.

| Route | Purpose |
|---|---|
| `GET /health` | `{status: ok\|degraded, service, busy, queued, active?, chromium: installed\|missing, memory:{current_mb,max_mb,peak_mb}, rss_mb, report_store?:{used_mb,total_mb,retention_days,reports}}`. Returns 503 when Chromium is missing. |
| `POST /v1/runs` | Body `{job_id, type, params}`. Returns 202 `{id, status:"queued", job_id}`, 400 on validation errors, 401 without a token, 429 when the queue is full. |
| `GET /v1/runs/:id[?since=n]` | The full `RunRecord`: `{id, job_id, type, params, status: queued\|running\|completed\|failed, events[], result?, error?, created_at, started_at?, completed_at?, duration_ms?}`. With `since=n` (non-negative integer, else 400) `events` holds only entries with `n > since`. Returns 404 for unknown ids or ids that have expired. A `case_run` record also has `report_html?: {available, bytes?, reason?}`, set when the run ended, also for a failed or aborted run. |
| `GET\|HEAD /v1/runs/:id/report/<path>` | A file of the run's Playwright HTML report (PLAYWRIGHT_HTML_REPORT.md), read from `EXECUTOR_REPORT_DIR/<id>/` on disk, so it outlives the 24 h run record. Content type from a fixed extension map, `X-Content-Type-Options: nosniff`, one `Range: bytes=a-b` honoured (206/416). 404 for a missing file, a directory, `meta.json`, any `.`/`..`/empty segment or backslash, a symlink out of the report, or a report published for another instance (`meta.json`). |

`type` must be `case_run` or `case_check` (anything else is a 400). The target URL is **never** taken from the request.

`events` is a ring of the last 500 `{n, at, level: info|warn|error, step, message}`; `n` is monotonic per run from 1. Both run types emit events.

`case_run` params (`validate.ts`, `caseFs.ts`; any other key is a 400):

| Param | Rule |
|---|---|
| `repo_dir` | Absolute. Its `realpath` must be strictly inside `EXECUTOR_REPO_POOL` and contain `playwright.config.ts`. |
| `case_code` | `^TC-[A-Z0-9]+-[0-9]{3,4}$` |
| `spec_paths` | 1..5 repo-relative paths ending `.spec.ts`, under `tests/web/`, `tests/api/rest/` or `tests/api/graphql/`, no `..`, no `mq` segment, must exist. Each `realpath` must stay inside the repo. |
| `env_file` | A file name matching `automation-*.env` that exists in `EXECUTOR_ENV_DIR` as a regular file (not a symlink). Never a path. Template: [automation.env.example](automation.env.example) (the real `automation-*.env` files are git-ignored). |
| `env` | Optional (CONFIGURATION_AND_SECRETS.md): the product's runner env saved in the qa-tool database, an object of string values. At most 100 variables, names `^[A-Za-z_][A-Za-z0-9_]{0,99}$` (not `__*`), each value at most 4 KiB and all together at most 32 KiB (UTF-8 bytes), no control character except a line break; `PATH`, `HOME`, `NODE_OPTIONS`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, the names the executor sets itself and `BRAIN_TOWN_*` are refused. When present the env file is **not read** (so `env_file` need not exist, but must still be a valid name: it maps the product for Brain Town), `checkEnvHosts` applies to the map, and every value (and each line of a multi-line value) is masked in events and the tail. `GET /v1/runs/{id}` never returns it (`publicRun`). Errors name variables, never values. |
| `repair` | Optional integer 0..99, attempt number (log only). |
| `repeat_each` | Optional integer 1..3. When present the run adds `--repeat-each=<n>` (absent: nothing is added, Playwright's default of 1). `RUN_TIMEOUT_SECONDS` covers all repetitions. |

`case_run` (`src/runs/caseRun.ts`): runs one test case of an automation repo clone. `npm ci` runs only when `sha256(package-lock.json)` differs from `node_modules/.qa-lock`. Then it runs `npx playwright test <specs> --project=<web-*|api-rest|api-graphql> -g <case_code> --workers=1 --retries=0 [--repeat-each=<n>] --reporter=json,list` with `VENDOR_E2E_RUN=<run key>` (`qa` + the last 18 alphanumerics of the run id: the automation repo requires 3-24 letters/digits), `TEST_ENV=staging` and the env file loaded. No executor browser is launched. Result: `{exit_code, passed, failed, skipped, report, tail, report_error?}`. `report` is the parsed `<repo>/.runs/<run key>/results.json` (at most 2 MiB, else `null` plus `report_error`). Counts come from `report.stats` (`passed` = expected + flaky). `tail` is the last 4 KiB of redacted stdout. A non-zero exit is still a `completed` run; a refused host, bad env file or failed `npm ci` makes the run `failed`. Event steps: `validate`, `install`, `run`, `report`, `done`.

`case_check` params (`validate.ts` `parseCheckParams`, `caseFs.ts`; any other key is a 400):

| Param | Rule |
|---|---|
| `repo_dir` | The `case_run` rule (absolute, `realpath` strictly inside `EXECUTOR_REPO_POOL`, holds `playwright.config.ts`). |
| `checks` | Non-empty array of `typecheck`, `lint`, `format`, `catalog`, no duplicates. Stored and run in that fixed order, whatever order the request used. |
| `files` | Array of 0..20 distinct repo-relative paths: `/`-separated, no empty/`.`/`..` segment, not absolute, no backslash or control character, not starting with `-`. Each must exist as a regular file whose `realpath` stays inside `repo_dir`. Empty only when `checks` is exactly `["typecheck"]` or `["catalog"]`; any `lint` or `format` needs at least one file. |

`case_check` (`src/runs/caseCheck.ts`): re-confines the params at run time, runs `npm ci` under the same lockfile-stamp rule as `case_run` (never a browser install), then each requested check in the repo clone:

| Check | Command (argument array, no shell) | Errors parsed from |
|---|---|---|
| `typecheck` | `npx tsc --noEmit -p tsconfig.json` | `file(line,col): error TSxxxx: msg`; a file-less `error TSxxxx: msg` becomes `tsconfig.json(0)` |
| `lint` | `npx eslint --format json <files>` | the JSON report, severity-2 messages only (warnings are not errors); a fatal parse error has code `parse-error` |
| `format` | `npx prettier --check <files>` | `[warn] <file>` → `<file>(0): prettier not formatted`; `[error] <file>: <msg> (l:c)` → `<file>(l): prettier <msg>` |
| `catalog` | `npm run catalog` | none: a failure reports its output lines |

The mobile project, `eslint .` and `prettier --check .` are never run. No env file is loaded (the child env is the minimal one, without any env-file key) and no browser is involved. Same queue (one run at a time), timeout and cgroup caps as `case_run`; every requested check runs even after one fails.

Result: `{exit_code, checks: [{name, ok, errors, tail}]}`. `exit_code` is 0 iff every check is `ok` (its command exited 0), else 1. `errors` holds at most 100 strings `<file>(<line>): <code> <message>` (repo-relative file, message on one line, redacted, each clipped to 300 chars); a failing check without a parsable error reports its last 20 output lines as `<check>(0): <check> <line>`. `tail` is the last 4 KiB of the check's redacted stdout and stderr (for `lint`, the normalised error list plus stderr instead of the JSON report). A refused path or failed `npm ci` makes the run `failed`. Event steps: `validate`, `install`, one per check name, `done` (ESLint's JSON stdout is not emitted as events).

HTML report (PLAYWRIGHT_HTML_REPORT.md): unless `EXECUTOR_HTML_REPORT=0`, `html` is added to `--reporter` and the child gets `PLAYWRIGHT_HTML_OUTPUT_DIR=<repo>/.runs/<run key>/report` and `PLAYWRIGHT_HTML_OPEN=never` (set last). After the run, also after an abort or timeout (`src/reports.ts` `publishReport`): no `index.html` gives `reason: no report written`; a report over `EXECUTOR_REPORT_MAX_MB` is deleted (`too large`); the publish gate reads `results.json` in full (parsed, text attachment bodies base64-decoded) and every text file of `report/data`, and withholds the report (`withheld: …`, deleted, a `warn` event naming the place, never the value) on the value of an env variable named like a credential (`*_PASSWORD`, `*_PASS`, `*_TOKEN`, `*_SECRET`, `*_API_KEY`, `*_ACCESS_KEY`, `*_PRIVATE*`, `*_COOKIE`, `*_SESSION`, 4+ chars), the Brain Town token, or a long token shape (`Bearer` + 20 chars, `ghp_…`, `github_pat_…`, `gaos_…`, URL `user:password@`); a missing or unreadable `results.json` also withholds it. Base URLs and other env values are not checked (they appear in almost every report). A kept report is moved to `EXECUTOR_REPORT_DIR/<run id>/` (copy on `EXDEV`) with `meta.json` `{instance, created_at}`. `<run key>/report` and `<run key>/test-results` are deleted either way. Result and run record: `report_html`. Reports older than `EXECUTOR_REPORT_RETENTION_DAYS` are swept at start and hourly, and after each publish the oldest are deleted until the store fits `EXECUTOR_REPORT_TOTAL_MB`.

Evidence video (`record_video: true`, `src/videoCursor.ts`, `evidence/video-cursor.cjs`): the run uses a generated `.qa-evidence-<run key>.config.ts` that wraps the repo's config with `video: 'on'`. Playwright records page pixels only and its mouse is synthetic, so a video has no cursor by itself. Unless `EXECUTOR_VIDEO_CURSOR=0`, the generated config also installs an overlay: Playwright loads the config in every worker process, where the file wraps `launch`/`connect`/`newContext`/`launchPersistentContext` of the repo's own Playwright, so every context (the `page` fixture, `browser.newContext()`, popups) gets an init script that draws an arrow and a click ripple. The repo needs no change, `NODE_OPTIONS` is not used, and a run without `record_video` never loads the file. The overlay adds no waits. It is one `<qa-video-cursor>` element after `<body>`: closed shadow root, `aria-hidden`, `pointer-events: none`, top layer, no inline style or script text (CSP and Trusted Types safe). It follows pointer events, moves to the field when the test types (`fill`, `press`, `selectOption`), and is drawn by the frame the pointer is in. Every failure is swallowed: the video then has no cursor, the test is not affected. Limits: the arrow also appears in screenshots taken during an evidence run (a pixel comparison such as `toHaveScreenshot` can differ), and it is not drawn inside an iframe that disallows scripts.

Navigation (NAVIGATION_MAP.md 3.5): when `reporters/nav-reporter.cjs` exists, loads with `require()` at start and `EXECUTOR_NAV_REPORTER` is not `0`, the run uses `--reporter=json,list,<abs path>` and `QA_NAV_OUTPUT=<repo>/.runs/<run key>/nav.json` (a stale file is removed first). The reporter records each `page.goto` and each API request step per test (URL resolved against the project's `baseURL`, origin and pathname only, never the query; at most 500 aggregated entries) for Playwright 1.5x (`GET "<url>"`) and 1.6x (`step.params`). The result then has `nav: {version: 1, truncated, entries: [{title, file, project, kind: web|api, method, host, path, hits}]}` (read with the `results.json` guards, at most 256 KiB; absent or invalid: no `nav` and a `warn` event). The reporter never throws.

Brain Town (`reporters/brain-town-reporter.cjs`, `src/brainTownReporter.ts`): when `BRAIN_TOWN_URL` is set, the file loads and `EXECUTOR_BRAIN_TOWN_REPORTER` is not `0`, the reporter is appended to `--reporter`, and the child gets `BRAIN_TOWN_URL`, `BRAIN_TOWN_TOKEN`, `BRAIN_TOWN_ORG` and `BRAIN_TOWN_PRODUCT` (set last, so an env file cannot override them). Per run (one spec file executed once, `run` = `VENDOR_E2E_RUN`) it POSTs `qa.run.started` (`spec`, `steps` read from the spec source), one `qa.step` per top-level `test.step` (`index`, `step`, `status` passed|failed, `duration_ms`) and `qa.run.finished` (`spec`, `passed`, `failed`, `total`, `duration_ms`) with `Authorization: Bearer <token>`. Contract: 2 s timeout per request, errors swallowed, no retries, events sent in order and dropped after the first failure, `onEnd` waits for the queue; titles, statuses and counts only (no error text, page content or screenshots). The product key is `BRAIN_TOWN_PRODUCTS` (`<id>=<key>` for `automation-<id>.env`), else `BRAIN_TOWN_PRODUCT`, else `product-<id>`. Only steps written as `await test.step('name', …)` are reported. The token is masked in events and logs.

Per instance: each qa-tool instance reports to its own Brain Town integration. Name its token in `EXECUTOR_EXTRA_TOKENS` as `<name>:<token>` (for example `personal:<token>`; `EXECUTOR_TOKEN` and bare tokens are the default instance) and set `BRAIN_TOWN_URL__<NAME>`, `BRAIN_TOWN_TOKEN__<NAME>`, `BRAIN_TOWN_ORG__<NAME>`, `BRAIN_TOWN_PRODUCT__<NAME>` and `BRAIN_TOWN_PRODUCTS__<NAME>` (`NAME` upper-cased, `-` becomes `_`). The executor picks the instance from the bearer token of the request that queued the run. A named instance without its own `BRAIN_TOWN_URL__<NAME>` has the reporter off; it never falls back to the default instance's URL or token. `EXECUTOR_BRAIN_TOWN_REPORTER=0` turns off every instance. These values are secrets: they live in the executor's env file on the host (`~/.config/qa-automation/playwright-executor.env`), never in CI or the repo.

### Configuration (env only, `src/config.ts`)

`.env.example` lists every key:

| Key | Purpose |
|---|---|
| `EXECUTOR_BIND`, `EXECUTOR_PORT` | Listen address. Production uses `10.8.0.9:8141`. |
| `EXECUTOR_TOKEN` | Bearer token, at least 32 chars. Also set in the backend's `PLAYWRIGHT_EXECUTOR_TOKEN`. |
| `EXECUTOR_EXTRA_TOKENS` | Optional comma list of more tokens (each at least 32 chars), so several qa-tool instances can share one executor and be revoked separately. An entry may be `name:token` (name matches `[a-z][a-z0-9_-]{0,31}`, lower-cased) to name the instance for per-instance Brain Town config; a bare token is the default instance. |
| `TARGET_STAGING_URL` | Optional. Only seeds the default `EXECUTOR_ALLOWED_HOSTS` (its host). |
| `RUN_TIMEOUT_SECONDS` | Per-run limit (900). |
| `MAX_QUEUE` | Maximum waiting runs (10). |
| `EXECUTOR_REPO_POOL` | `case_run`: directory of automation repo clones (default `/home/qa/devel/projects/qa-automation-tools/repos`). |
| `EXECUTOR_ENV_DIR` | `case_run`: directory of `automation-<productId>.env` files, mode 600 (default `~/.config/qa-automation`). |
| `EXECUTOR_NAV_REPORTER` | `0` turns the navigation reporter off (default on when the file loads). |
| `EXECUTOR_VIDEO_CURSOR` | `0` turns the mouse cursor in evidence videos off (default on when the file loads). |
| `BRAIN_TOWN_URL`, `BRAIN_TOWN_TOKEN` | Brain Town ingest URL and bearer token (secrets, env file only). Unset URL: reporter off. |
| `BRAIN_TOWN_ORG`, `BRAIN_TOWN_PRODUCTS`, `BRAIN_TOWN_PRODUCT` | Org (default `example-org`) and product key mapping (see above). |
| `BRAIN_TOWN_*__<NAME>` | The same five variables for the named instance `<NAME>` (see "Per instance" above). |
| `EXECUTOR_BRAIN_TOWN_REPORTER` | `0` turns the Brain Town reporter off. |
| `EXECUTOR_HTML_REPORT` | `0` turns the HTML report off (default on). |
| `EXECUTOR_REPORT_DIR` | Published reports (default `$HOME/.local/share/playwright-executor/reports`, outside the repo pool). |
| `EXECUTOR_REPORT_RETENTION_DAYS`, `EXECUTOR_REPORT_MAX_MB`, `EXECUTOR_REPORT_TOTAL_MB` | Retention in days (7, 1-365), per-report cap (100 MB) and total cap (3072 MB). Out of range fails startup, like the other integer keys. |
| `EXECUTOR_ALLOWED_HOSTS` | `case_run`: comma-separated hostnames (`*.suffix` allowed) that the env file's http(s) URL values may point at. Default: the `TARGET_STAGING_URL` host, else none. |

## Invariants

- **One run at a time.** `RunQueue` (`src/queue.ts`) has concurrency 1, and after an abort it waits for the old run to unwind before starting the next one, which keeps the service inside its 2.5 GiB cgroup.
- **Timeouts kill the run.** When a run exceeds `RUN_TIMEOUT_SECONDS`, its `AbortSignal` fires, the child process group is killed, and the run is marked `failed`.
- **No secrets in source or logs.** Logs never print the token or env-file values.
- **No AI, no backend calls.** The pull model means the executor needs no backend credentials (hard rule 2).
- **State is in memory.** Run records last 24 h and are lost on restart. The backend marks its own orphaned jobs as failed at startup (`FailOrphanedJobs`).
- **`case_run` / `case_check` child processes.** Spawned with argument arrays (no shell), in their own process group (abort or timeout sends SIGTERM, then SIGKILL, to the group). The child env is `PATH HOME USER LANG LC_ALL TZ TMPDIR PLAYWRIGHT_BROWSERS_PATH XDG_RUNTIME_DIR CI NO_COLOR` plus only the chosen env file's keys; the executor's own token and credentials never reach it. `npm ci` gets no env-file keys. `case_check` children get no env-file keys at all.
- **`case_run` refusals.** The run fails before spawning unless every http(s) URL value in the env file is on `EXECUTOR_ALLOWED_HOSTS` (and at least one exists) and the env file is mode 600. Paths are re-confined at run time, after POST. `mq` specs are refused.
- **Output is redacted.** Env-file values (4+ chars, `case_run` only), `gh*_`/`github_pat_`/`gaos_` tokens, `Bearer` tokens and URL userinfo are masked, then each line is clipped to 300 chars.
- **Never bind `0.0.0.0`.** `install.sh` refuses to.

## Side Effects

- Runs `npm ci` and `npx playwright test` in the repo-pool clone; tests drive a real browser against the env file's hosts.
- Writes the HTML report of each `case_run` below `EXECUTOR_REPORT_DIR` (deleted after the retention period or over the total cap) and deletes `<run key>/report` and `<run key>/test-results` in the repo-pool clone.
- Writes JSON lines to stdout, which journald collects (`journalctl --user -u playwright-executor`).

## Verification

```bash
cd playwright-executor
mise exec -- npm ci
mise exec -- npm run typecheck
mise exec -- npm test          # unit: auth, case_run/case_check validation and runners, check parsers, queue ordering/timeout, HTTP API
mise exec -- npm run build
```

For production verification (limits, a real run, and backend integration), see [deploy/playwright-executor/README.md](../deploy/playwright-executor/README.md#verification).

- Env files (`parseEnvFile`): double-quoted values expand `\n` and may span lines, so a PEM key fits (`KEY="-----BEGIN PUBLIC KEY-----\n..."`). Single-quoted values stay literal.
- For web specs the executor also runs `npx playwright install chromium` on every run (idempotent, quick when the build is present): the repo pins its own Playwright version whose browser build may not be in the user cache. There is no stamp, because Playwright can garbage-collect that build from the cache after a stamp was written (e.g. once the worktree that recorded it is removed); a leftover `node_modules/.qa-browsers` is ignored.
