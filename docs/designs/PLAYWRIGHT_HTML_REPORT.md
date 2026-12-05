# PLAYWRIGHT_HTML_REPORT: open the Playwright HTML report of an executor run from the dashboard

*   **Author:** ardihikaru (drafted by Claude)
*   **Status:** Rev 5 (2026-12-05), **implemented** as the **minimal version** the product owner chose (section 13, which **supersedes** the sandbox and capability URL parts of sections 3-12), plus the Runs tab link with its `pw_runs` column (section 14). Not deployed; the migration has not been run anywhere.
*   **Depends on:** [PLAYWRIGHT_EXECUTOR.md](PLAYWRIGHT_EXECUTOR.md) (pull model, bearer token, `case_run`), [CASE_AUTOMATION.md](CASE_AUTOMATION.md) (`case_run`, `case_create`, `executorRunner.RunCase`), [RUN_HISTORY.md](RUN_HISTORY.md) (`pw_runs`, the Runs tab).
*   **Supersedes:** the PLAYWRIGHT_EXECUTOR.md non-goal "Serving screenshots over HTTP", but only for the HTML report of a `case_run` executor run (section 2).

## 1. Problem

The user asked whether the QA tools can open the report of a test run and, if not, to build it.

What exists today:

*   **Counts only.** The job page (`dashboard/src/views/JobView.tsx`, "Report" section) shows Passed / Failed / Skipped, the event log and a 4 KiB stdout tail. The Runs tab of `/history` (`dashboard/src/views/history/RunsTab.tsx`) lists every `pw_runs` row with its counts and per-case durations.
*   **The raw report is thrown away.** The executor returns Playwright's JSON report in `result.report` (`playwright-executor/src/runs/caseRun.ts`, capped at 2 MiB). The backend parses it and then deletes it (`ai-backend/internal/api/case_automation.go` `finishCaseRun`: "the raw report is not kept"). `executorRunner.RunCase` (same file, `case_create`) never stores it either.
*   **No HTML report is produced.** `caseRun.ts` passes `--reporter=json,list[,nav][,brain-town]` on the command line. That list replaces the `reporter` array of the automation repo's `playwright.config.ts`, which would otherwise write an HTML report to `.runs/<run id>/report`.
*   **Failure artifacts are already on disk, unused.** The automation repo sets `outputDir: .runs/<VENDOR_E2E_RUN>/test-results`, `screenshot: 'only-on-failure'` and `video: 'retain-on-failure'`. The executor runs with `CI=1` and `--retries=0`, so `trace: 'on-first-retry'` never records a trace. Each failed web test therefore leaves a PNG. Note that the automation repo's role sessions (`tests/**/role-session.ts`) record video and attach `video-<role>` plus `graphql-<role>.json` (mutation variables) on **every** test, passing or failing, so a WebM and a JSON land in the repo-pool clone under `.runs/<key>/test-results/`. Nothing serves or deletes them; the automation repo's comment says `.runs/` is "never auto-deleted".

So a QA engineer who sees "TC-XXX-001 failed" has to ssh to app-host to learn why.

## 2. Goal and non-goals

Goal: from the job page and from the Runs tab, a user opens **the standard Playwright HTML report** of an executor run in a new browser tab. It shows the test list, errors with stack traces, steps, stdout/stderr, and the failure screenshot and video.

Scope: executor runs only. That means each `case_run` job (one run) and each executor run of a `case_create` job (one per repair attempt, `pw_runs.run_index`).

Non-goals:

*   Reports for `pw_runs` rows from CI or a dashboard upload (`source` `ci` / `upload`). Their HTML never reaches the QA tools.
*   The Playwright **trace viewer**. Traces are not recorded today (section 1). If an automation repo turns traces on, the report shows the trace attachment as a download only (3.6).
*   Changing the automation repo's `playwright.config.ts`, or its `screenshot` / `video` / `trace` settings.
*   Storing reports in MySQL or in object storage, or keeping them past the retention window (3.4).
*   Anything sent to GAOS, `kb_case_results`, the verdict logic, or the JSON report handling. The backend still drops `result.report` exactly as today.
*   Reports of runs that finished before the deploy.

## 3. Decisions

1.  **The executor produces the report.** `caseRun.ts` adds `html` to the `--reporter` list and sets, last in the child env (so an env file cannot redirect it), `PLAYWRIGHT_HTML_OUTPUT_DIR=<repo>/.runs/<key>/report` and `PLAYWRIGHT_HTML_OPEN=never`. Playwright's HTML reporter copies every attachment (screenshot, video, text) into `report/data/`, so the report folder is self-contained.
2.  **The executor keeps the report, and the backend pulls it.** This keeps the pull model of PLAYWRIGHT_EXECUTOR.md: the executor never calls the backend, and the backend needs no new credentials.
    *   After the run (any exit code, and also after a timeout or abort once the child is gone), the executor moves `.runs/<key>/report` to `EXECUTOR_REPORT_DIR/<run id>/`. The default is `~/.local/share/playwright-executor/reports`, outside the repo pool, so a re-clone or `git clean` of a pool repo cannot touch it.
    *   It then deletes `.runs/<key>/test-results` (its files are now copies inside the report). `results.json` and `nav.json` are read before this step, as today.
    *   The move runs only if the publish gate (3.5) passes. Otherwise the report folder is deleted.
    *   The result gains `report_html: {available: bool, bytes: int, reason?: string}`. `reason` is one of `no report written`, `too large`, `withheld: secret found`, `disabled`.
    *   New route, same bearer as `/v1/runs`: `GET /v1/runs/{id}/report/{path}`. The id matches `^[A-Za-z0-9-]+$`. The path is resolved with `path.resolve` plus `within(reportRoot/<id>, realpath)` (the existing `caseFs.within`). Directories, symlinks pointing outside, and missing files return 404. Content-Type comes from a fixed extension map (`.html`, `.js`, `.css`, `.png`, `.jpeg`, `.webm`, `.txt`, `.json`, `.svg`, `.zip`); anything else is `application/octet-stream`. `Range` requests are honoured so videos can seek. The route does not depend on the in-memory run (24 h TTL); it reads the disk only.
3.  **The backend proxies the report under a capability URL (decided: not under the session cookie).**
    *   `GET /api/jobs/{jobId}/report` takes the normal cookie auth and the same visibility as `GET /api/jobs/{jobId}`. It accepts an optional `?run=<pw_runs.id>` for `case_create`; without it, it uses the job's latest executor run. It returns `{url, expires_at}`, where `url = /api/report-view/<token>/index.html`. If there is no report, it returns 404 `{error, reason}` with the executor's `report_html.reason`.
    *   `token` = base64url(`executor_run_id` `.` `expiry unix` `.` HMAC-SHA256(key, `executor_run_id|expiry|user_id`)). The key is `REPORT_VIEW_SECRET`; when that is empty the feature is off and the route returns 503. Lifetime: 1 h.
    *   `GET /api/report-view/{token}/{path}` is gated by the token alone. It is added to the pre-`requireAuth` dispatch the same way `IsGAOSInboundPath` is, and mirrored in `auth/middleware.go:IsAuthAllowList` documentation. The backend checks the HMAC and the expiry, then streams `executor GET /v1/runs/{id}/report/{path}`. It forwards `Range`, `Content-Type`, `Content-Length` and `Content-Range`, and forwards no other executor header and no cookie.
    *   Why not the cookie: the report must be sandboxed (3.6), which gives it an opaque origin. Requests from an opaque origin are cross-site, so the `SameSite=Lax` session cookie (`auth_helpers.go:setSessionCookie`) is not sent with its sub-resource loads (the `data/*.png`, the `*.webm`), and every attachment would return 401.
4.  **Retention and size.**
    *   `EXECUTOR_REPORT_RETENTION_DAYS` defaults to 7, which matches the "artifacts stay on app-host disk for 7 days" line in PLAYWRIGHT_EXECUTOR.md. A sweep at startup and every hour deletes `EXECUTOR_REPORT_DIR/<id>` folders whose mtime is older than that.
    *   `EXECUTOR_REPORT_MAX_MB` defaults to 100 per report (Rev 2, 11.6). A report above it is deleted with reason `too large`.
    *   `EXECUTOR_REPORT_TOTAL_MB` defaults to 3072 (Rev 2, 11.6). After each move, the oldest folders are deleted until the total is under the cap.
    *   The dashboard shows "Report expired" when the backend's proxy gets a 404 for `index.html` and the run is older than the retention period.
5.  **Publish gate (secrets).** The executor already knows the run's secret values (`secretValues(...)` in `caseRun.ts`, the same list `redact` uses for events). Before the move, it scans for any secret value of 4 characters or more, as raw bytes:
    *   `results.json` in full (not the 2 MiB-capped parse). It holds the same errors, stdout and stderr that the HTML report embeds, compressed inside `index.html` where a scan cannot see them.
    *   Every `report/data/*` file whose extension is `.txt`, `.json`, `.md`, `.log` or `.html`.

    A hit withholds the report (`reason: withheld: secret found`) and emits a `warn` event that names the file but not the value. Binary attachments (PNG, WebM) are not scanned. Note that a screenshot can show staging data on screen (section 5).
6.  **Sandbox.** Every proxied response carries:
    *   `Content-Security-Policy: sandbox allow-scripts allow-popups allow-downloads; default-src 'self' 'unsafe-inline' data: blob:; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; frame-ancestors 'none'`
    *   `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: private, max-age=300`.

    The sandbox without `allow-same-origin` runs the report's script in an opaque origin, so it cannot read dashboard storage or call `/api/*` as the user. The Playwright report app is a single static page with inline scripts and relative `data/` URLs, and works in that setting. The trace viewer needs a service worker and does not, which is one more reason traces stay a non-goal (2).
7.  **Which executor run.**
    *   `pw_runs` gains `executor_run_id VARCHAR(64) NOT NULL DEFAULT ''`, guarded `ALTER` with `-- skip-if` on `information_schema.columns`, the same as `product_settings.knowledge_format`.
    *   `RunIn` gains `ExecutorRunID`. `finishCaseRun` passes `result["executor_run_id"]`, and `executorRunner.RunCase` passes `final.ID`.
    *   The job's `result.report_html` is copied from the executor result so the job page knows without a second call. For `case_create`, the latest run's value is stored in the job payload as `report_html`.
8.  **Dashboard.**
    *   Job page, "Report" section: an **Open report** button when `report_html.available`. It calls `GET /api/jobs/{id}/report` and opens the returned `url` with `window.open(url, '_blank', 'noopener')`, so the button never holds a long-lived link. Otherwise a muted line shows the reason. For `case_create`, the button opens the latest attempt and a small list opens the others.
    *   Runs tab: rows of source `case-run` / `case-create` that have an `executor_run_id` get a report icon link with the same behaviour.
    *   A run older than the retention period shows "Report expired (kept N days)" without a request.
9.  **Kill switches.** `EXECUTOR_HTML_REPORT=0` on the executor stops step 3.1 (`reason: disabled`). An empty `REPORT_VIEW_SECRET` on the backend makes both new backend routes return 503 and hides the buttons; `/api/settings` exposes `report_view: bool`.

## 4. Data

```sql
-- skip-if: SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'pw_runs' AND column_name = 'executor_run_id'
ALTER TABLE pw_runs ADD COLUMN executor_run_id VARCHAR(64) NOT NULL DEFAULT '' AFTER job_id;
```

There is no index: the column is read only through a `pw_runs.id` or `job_id` lookup. Existing rows keep `''`, which means no report.

## 5. Security and privacy

*   **Trust boundary.** The report's content comes from the SUT (page text in error messages, screenshots, videos). The sandbox (3.6) keeps it from acting as the user on the dashboard origin.
*   **Capability token.** A token works for one executor run, for 1 h, for anyone holding the URL. Mitigations: it is minted per click and never rendered into the page, it is bound to the minting user in the HMAC for audit (the backend logs `user_id`, `job_id` and `run_id` when it mints a token), `Referrer-Policy: no-referrer` stops it leaking through links in the report, and access logs drop the path (11.4).
*   **Secrets.** The publish gate (3.5) covers env-file and runner-env values. Credentials that never pass through the executor (for example a password typed from a fixture file) are not known to the gate. Note that the same text already reaches the event log today.
*   **Patient data on screen.** Screenshots and videos show SUT **staging**. Whether staging holds real patient data is a product-owner question (**Q1**). If it does, video must be turned off for executor runs (`--video` cannot be set from the CLI; it would need an automation-repo change, which is a non-goal) or the feature limited to API specs.
*   **Executor exposure.** The new executor route is bearer-protected like `/v1/runs`, binds `10.8.0.9` only (hard rule 6), and reads only below `EXECUTOR_REPORT_DIR`.

## 6. Resource impact (app-host: 4 vCPU, 3.8 GiB, executor cgroup 2.5 GiB / 60 % CPU)

*   The HTML reporter runs inside the same `npx playwright test` process, in the executor's cgroup. For one-case runs, it adds about 1 s and a few MB.
*   Disk: at most `EXECUTOR_REPORT_TOTAL_MB` (5 GiB by default). The current, unbounded `.runs/<key>/test-results` growth in pool clones stops (3.2). **Q3:** confirm that app-host's free disk allows 5 GiB.
*   Bandwidth: videos stream through backend → dashboard nginx → edge. `client_max_body_size` does not apply to responses. The backend uses `io.Copy` with no buffering of the whole file.

## 7. Target files

*   `playwright-executor/src/runs/caseRun.ts`: reporter list, env, move and delete, `report_html`.
*   `playwright-executor/src/reports.ts` (new): publish gate, move, retention and total sweep, and the file resolver.
*   `playwright-executor/src/server.ts`: the `GET /v1/runs/{id}/report/{path}` route.
*   `playwright-executor/src/config.ts`: `EXECUTOR_REPORT_DIR`, `EXECUTOR_REPORT_RETENTION_DAYS`, `EXECUTOR_REPORT_MAX_MB`, `EXECUTOR_REPORT_TOTAL_MB`, `EXECUTOR_HTML_REPORT`.
*   `playwright-executor/src/types.ts`, `playwright-executor/.env.example`, `playwright-executor/README.md`.
*   Tests: `playwright-executor/test/caseRun.test.ts`, `playwright-executor/test/reports.test.ts` (new), `playwright-executor/test/server.test.ts`.
*   `ai-backend/internal/services/executor/` (client): `Report(ctx, runID, path, rangeHeader) (*http.Response, error)`.
*   `ai-backend/internal/api/report_view.go` (new): the mint and proxy handlers, the token, and the headers.
*   `ai-backend/internal/api/job_events.go`: the `report` sub-route in `handleJobSub`. `ai-backend/internal/api/router.go`: the pre-auth dispatch of `/api/report-view/`.
*   `ai-backend/internal/auth/middleware.go`: the `IsAuthAllowList` documentation mirror.
*   `ai-backend/internal/api/case_automation.go`: `ExecutorRunID` into `recordRun`, and `report_html` into the result or payload.
*   `ai-backend/internal/services/caseauto/`: `RunResult.ReportHTML` and `RunResult.ExecutorRunID` (11.2).
*   `playwright-executor/src/queue.ts`: `report_html` on the run record, kept on failed runs (11.2).
*   `deploy/qa-tool/nginx.dashboard.conf`, `deploy/qa-tool/nginx-edge.conf`: `access_log off` and `proxy_buffering off` for `/api/report-view/` (11.4).
*   `ai-backend/internal/services/runhistory/`: `RunIn.ExecutorRunID`, the insert, and the API field.
*   `ai-backend/internal/db/migrations.go`: the section 4 statement.
*   `ai-backend/internal/api/settings.go`: `report_view`.
*   `ai-backend/.env.example`, `deploy/qa-tool/.env.prod.example`: `REPORT_VIEW_SECRET`.
*   `ai-backend/internal/api/README.md`: the route contract.
*   Tests: `ai-backend/internal/api/report_view_test.go` (new).
*   `dashboard/src/views/JobView.tsx`, `dashboard/src/views/history/RunsTab.tsx`, `dashboard/src/views/history/api.ts`, `dashboard/src/views/knowledge/api.ts` (the `JobReport` type).
*   `this-qa-automation-system-playwright/`: one API test (mint, then fetch `index.html` with no cookie gives 200 and the CSP header; an expired or tampered token gives 403), and one dashboard test (the button opens a new tab).
*   `docs/designs/SITEMAP.md`, plus one line in `docs/designs/PLAYWRIGHT_EXECUTOR.md` Non-Goals pointing here.

## 8. Verification

*   Executor: `cd playwright-executor && mise exec -- npm test`. Cases: report moved and `available`; secret in `results.json` gives withheld and no folder; over the size cap gives deleted; total cap evicts the oldest; retention sweep; path traversal (`../`, `%2e%2e`, symlink out) gives 404; `Range` gives 206.
*   Backend: `cd ai-backend && go build -mod=mod ./... && go test -mod=mod ./...`. Cases: token round trip; tampered, expired or wrong-run token gives 403; empty secret gives 503; the proxy forwards only allowed headers and sets the CSP; a job without a report gives 404 with the reason; `recordRun` stores `executor_run_id`.
*   Dashboard: `npm run lint`, `npm run build`.
*   Local end to end against a local executor and the SUT staging: one passing and one deliberately failing web case. Open the report, check that the screenshot renders and the video plays and seeks inside the sandbox, and that DevTools shows `origin: null` and no cookie on `data/` requests.
*   Migration on a scratch DB, run twice (idempotent).

## 9. Alternatives weighed

*   **Store the JSON report and render our own detail page** (the recommended option, which the user did not choose). It needs no executor change and no sandbox, but shows no screenshots or video and reimplements Playwright's UI.
*   **Backend copies the report out (zip) and stores it in MinIO or a volume.** This survives an app-host disk loss, but adds a storage dependency the compose stack does not have and doubles the disk use. Rejected because of the 7-day retention.
*   **Serve the report on its own subdomain** (for example `qa-report.<domain>`) with the cookie scoped away. That would allow the trace viewer, but needs a new edge vhost, a certificate and a cookie-scope review on shared infra (hard rule 5). Kept as a follow-up if traces are wanted.
*   **Serve under the session cookie without a sandbox.** Rejected: SUT-derived content would run script with the user's session.

## 10. Open questions

*   **Q1** ~~real patient data on staging~~ answered in 12.1.
*   **Q2** ~~edge access_log~~ decided in 11.4.
*   **Q3** ~~app-host free disk~~ not confirmed yet; handled by configuration (12.2).
*   **Q4** ~~1 h token lifetime~~ accepted, and configurable (12.2).

## 11. Review round 1 resolutions (supersede earlier wording)

The goldfish review (`.dev/docs/PLAYWRIGHT_HTML_REPORT-review-1.md`) returned NOT READY: 1 blocker, 6 majors and 10 nits. The resolutions follow.

1.  **B1: the report crashes in an opaque origin.** Confirmed: `playwright-core/lib/vite/htmlReport/report.js` (1.64.1) reads `localStorage[e]` with no guard, and in a sandbox without `allow-same-origin` that throws before render. **Decision:** at move time, the executor inserts one inline `<script>` as the first child of `<head>` in `index.html`. It defines `window.localStorage` and `window.sessionStorage` as in-memory `Storage`-like objects with `Object.defineProperty`, inside a `try`. The CSP of 3.6 is unchanged. **Gate:** a spike must prove the patched report renders, shows a screenshot, and plays and seeks a video under the exact CSP in Chromium and Firefox before implementation starts. If the spike fails, the design switches to the dedicated-origin alternative (section 9), and that switch needs a new review round.
2.  **M1: reports of aborted, timed-out or failed runs.**
    *   The executor publishes the report in a `finally` around `runProc` once the child is gone, so abort and timeout are covered too.
    *   `report_html` is a field of the executor's run record, not of `result`, so it survives `queue.finish(..., 'failed')`. `GET /v1/runs/{id}` returns it, and the report route reads only the disk.
    *   Backend: the mint endpoint resolves a `case_run` job's run from `job.Result.executor_run_id` (set by `jobs_executor.go` at submit time), not from `pw_runs`.
    *   For `case_create`, every executor attempt, failed or not, appends `{run_index, executor_run_id, report_html}` to the job payload's `executor_runs` list. `pw_runs.executor_run_id` stays as an additional link for the Runs tab, written only where `recordRun` already runs.
3.  **M2: the secret gate missed attachment bodies.** The gate now scans what is published:
    *   It reads the zip embedded in the HTML report's `index.html`, parses the report JSON, and walks **every decoded string**. That includes attachment `body` values, after base64-decoding the text, JSON and Markdown content types.
    *   It also scans each `data/*` text file, and `results.json` after JSON parsing, which removes the escaping problem.
    *   Besides the run's secret values, it applies `redact.ts`'s patterns (Bearer, `ghp_`, URL userinfo). Any hit withholds the report.
    *   If the embedded zip cannot be parsed, the report is withheld (fail closed), so a future Playwright format change cannot slip past the gate.
4.  **M4 / Q2: logging.** `location /api/report-view/` gets `access_log off` and `proxy_buffering off` in the dashboard nginx and the edge nginx. The edge change runs `sudo nginx -t` first and adds no `default_server` (hard rule 5). The backend never logs the request path of that route; it logs only the run id after verification.
5.  **M3: the token.** Format: `base64url(run_id "." exp "." uid "." mac)`, where `mac = HMAC-SHA256(REPORT_VIEW_SECRET, run_id|exp|uid)`. The verifier recomputes the MAC from the carried fields and compares it in constant time. `uid` is for audit only and grants nothing.
6.  **M5: video and GraphQL variables on every test.** Section 1 is corrected. Q1 (real patient data on staging) **blocks release**, not design. Default caps change to `EXECUTOR_REPORT_MAX_MB=100` and `EXECUTOR_REPORT_TOTAL_MB=3072`, pending Q3.
7.  **M6.** `caseauto.RunResult` gains `ExecutorRunID` and `ReportHTML` (target files updated).
8.  **Nits, all accepted:**
    *   The move handles `EXDEV` with copy, fsync, then remove.
    *   Startup deletes stale `.runs/*/report` and `.runs/*/test-results` older than 1 h in pool repos.
    *   `meta.json` next to each report records the owning executor instance, and the route refuses other instances' tokens.
    *   With `?run=`, mint checks that the run belongs to `jobId`.
    *   The proxy forwards `Accept-Ranges` and the 206 / 416 statuses, and rejects `..`.
    *   The CSP becomes `sandbox allow-scripts allow-popups allow-downloads; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self' data:; frame-ancestors 'none'`.
    *   The content-type map adds `.jpg` and `.md`.
    *   The dashboard opens the tab synchronously and then sets its location, to avoid the popup blocker.
    *   "Report expired" is decided by a 404 from the proxy (age or eviction), not by age alone.
    *   Deleting `test-results` was checked as safe: no reporter reads it, and the specs' `exchanges.jsonl` / `run.json` live in `runDir`.

## 12. Product owner decisions (2026-12-05) and configuration (supersede earlier wording)

1.  **Q1: staging holds no real patient data.** Failure screenshots, videos and the `graphql-<role>.json` attachments are acceptable in a report that any logged-in QA tools user can open. Q1 no longer blocks release. The publish gate (11.3) still applies, because it protects credentials, not patient data.
2.  **Q3 and Q4: everything is configuration, nothing is hard-coded.**
    *   Q3: app-host's free disk has not been confirmed. It is expected to be large, but the defaults stay conservative.
    *   Q4: the 1 h lifetime is accepted as the default.
    *   Every limit below is read from the environment at startup, with the default shown. An invalid value (non-numeric, or ≤ 0 where a positive value is required) is logged and the default is used. The service does not fail to start.
    *   `/health` of the executor reports the effective values and the current total (`report_store: {used_mb, total_mb, retention_days}`), so the cap can be raised once the disk is known, without a code change.

| Variable | Component | Default | Meaning |
|---|---|---|---|
| `EXECUTOR_HTML_REPORT` | executor | `1` | `0` turns report generation off (`reason: disabled`) |
| `EXECUTOR_REPORT_DIR` | executor | `~/.local/share/playwright-executor/reports` | Where published reports live (outside the repo pool) |
| `EXECUTOR_REPORT_RETENTION_DAYS` | executor | `7` | Age after which a report is deleted by the hourly sweep |
| `EXECUTOR_REPORT_MAX_MB` | executor | `100` | Per-report cap; a larger report is deleted (`reason: too large`) |
| `EXECUTOR_REPORT_TOTAL_MB` | executor | `3072` | Total cap; the oldest reports are evicted after each publish |
| `REPORT_VIEW_SECRET` | backend | *(empty = feature off, 503)* | HMAC key for report tokens, ≥ 32 random bytes, secret (never logged or printed) |
| `REPORT_VIEW_TTL_MINUTES` | backend | `60` | Token lifetime; clamped to 5-1440 |

    *   The executor variables go in `playwright-executor/.env.example` and the app-host env file `~/.config/qa-automation/playwright-executor.env`.
    *   The backend variables go in `ai-backend/.env.example` and `deploy/qa-tool/.env.prod.example`.
    *   Production sets `REPORT_VIEW_SECRET` per instance, so the default and `personal` instances must not share a key. Turning the feature on in production is part of the separate deploy approval.
    *   `REPORT_VIEW_TTL_MINUTES` replaces the fixed "1 h" in 3.3 and section 5. `/api/jobs/{id}/report` returns `expires_at` computed from it.

## 13. Minimal version, as implemented (2026-12-05; supersedes 3.3, 3.6, 3.7, 5, 7, 11.1, 11.4, 11.5 and the backend half of 12)

After the review, the product owner asked "isn't it just adding the HTML reporter and linking it to the job's run?", weighed the sandbox against its cost, and chose the **minimal version**. They accepted the residual risk that the report's script runs with the user's dashboard session: the script is Playwright's own, SUT text is rendered as text, and staging holds no real patient data (12.1).

**Kept from the earlier revisions**
*   The executor half: the html reporter (3.1), the move out of the pool and the deletion of `test-results` (3.2), the bearer `GET /v1/runs/{id}/report/{path}` route on disk (3.2), retention and caps (3.4 / 12.2), the per-instance `meta.json` check, `EXDEV`, `Range`, and publishing after an abort or timeout too (11.2). `report_html` sits on the run record.

**Changed**
1.  **Publish gate.** It scans `results.json` parsed, with text attachment bodies base64-decoded. Playwright's JSON report carries the same attachment bodies the HTML report embeds, so the embedded zip is not unpacked. It also scans every text file in `report/data`.
    *   It looks for the values of env variables **named like credentials** (`*_PASSWORD`, `*_PASS`, `*_TOKEN`, `*_SECRET`, `*_API_KEY`, `*_ACCESS_KEY`, `*_PRIVATE*`, `*_COOKIE`, `*_SESSION`), the Brain Town token, and long token shapes (`Bearer` plus 20 or more characters, `ghp_`, `github_pat_`, `gaos_`, URL `user:password@`).
    *   Checking **all** env values, as 3.5 said, would withhold every report, because base URLs appear in almost every error message. Event redaction still masks all values.
    *   A missing `results.json` withholds the report.
2.  **Backend.** `GET /api/jobs/{id}/report/{path...}` (`report_view.go`) works as follows:
    *   It uses the **normal cookie auth** and the same visibility as `GET /api/jobs/{id}`.
    *   It finds the run from `result.executor_run_id` plus `result.report_html` (`case_run`), or from `payload.report_html` (`case_create`, the latest attempt).
    *   It streams the executor file, forwarding `Range` and only `Content-Type`, `Content-Length`, `Content-Range`, `Accept-Ranges`, `Last-Modified` and `ETag`.
    *   It adds a fixed CSP: `default-src 'self'`, inline script and style, `data:`/`blob:` for media, `frame-ancestors 'self'`, `object-src 'none'`, `base-uri 'none'`, `form-action 'none'`. That keeps the report from loading anything from, or sending anything to, another origin.
    *   It also adds `nosniff`, `Referrer-Policy: no-referrer` and `Cache-Control: private, max-age=300`.
    *   Errors are plain text: 404 with the reason (no report, withheld, too large, not written, or expired), 503 with no executor, 502 when the executor fails.
3.  **Dropped.** The CSP sandbox, the `localStorage` shim and its spike (11.1), the HMAC token and `REPORT_VIEW_SECRET` / `REPORT_VIEW_TTL_MINUTES` (3.3, 11.5, 12.2), the nginx `access_log` change (11.4), and `pw_runs.executor_run_id` with its migration (3.7). There is **no schema change**.
4.  **Dashboard.** Only the job page changes. Its Report card shows **Open Playwright report**, a same-origin link that opens in a new tab, or the reason there is none. The Runs tab still links each run to its job page.
5.  **Configuration.** Integer keys out of range **fail startup**, like the executor's existing integer keys. This replaces "log and use the default" in 12.2.

**Verification done**
*   Executor: 46 tests. That is the existing 34, plus `test/reports.test.ts` and four `caseRun` report tests.
*   Backend: `go build`, and `go test ./...` with 489 passing, including `report_view_test.go`.
*   Dashboard: `tsc --noEmit`, `lint` and `build`.
*   Local end to end:
    1.  A real Playwright **1.64.1** run (one passing and one failing test, `--reporter=json,list,html` with `PLAYWRIGHT_HTML_OUTPUT_DIR`) was published by `publishReport`.
    2.  It was served by the real executor server and proxied by the real backend `Router`.
    3.  It was opened in headless Chromium. The test list rendered, the failure screenshot loaded (1280 px), the video was playable (`readyState 4`), and the JSON attachment showed. There were no console errors and no CSP violations.

**Follow-ups, not done:** the sandbox or a dedicated origin, if the risk acceptance changes. (The Runs tab link was done in section 14.)

## 14. Runs tab link and `pw_runs.executor_run_id` (2026-12-05; supersedes "Dropped: `pw_runs.executor_run_id`" in 13.3)

The product owner asked for the report link on each row of the Runs tab, which includes every `case_create` attempt and not only the latest.

1.  **Migration.** One guarded statement is appended to `ai-backend/internal/db/migrations.go` and registered in `skipif_test.go` `TestGuardedMigrationsAreKnown`:
    ```sql
    -- skip-if: SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'pw_runs' AND column_name = 'executor_run_id'
    ALTER TABLE pw_runs ADD COLUMN executor_run_id VARCHAR(64) NOT NULL DEFAULT '' AFTER job_id;
    ```
    There is no index: it is read together with `job_id`, through `idx_pw_runs_job`. Existing rows and CI/upload rows keep `''`, which means no link.
2.  **Writes.** `runhistory.RunIn.ExecutorRunID` goes into the `INSERT`. `finishCaseRun` passes `result.executor_run_id`, and `executorRunner.RunCase` passes the attempt's `final.ID`.
3.  **Reads.** `GET /api/history/runs` and `/runs/{id}` return `executor_run_id`.
4.  **Route.** `GET /api/jobs/{id}/reports/{run}/{path...}`.
    *   The run id sits in the **path**, not in a query string. The report loads `data/…` by relative URL, which would drop a query string and fall back to the latest run.
    *   The run must be the job's latest run, or a `pw_runs` row with this `job_id` and `executor_run_id`. Otherwise it is a 404, so one job's id cannot open another job's report.
    *   Older attempts have no stored report status. A withheld, oversized or expired report is the executor's 404 ("expired or was removed").
5.  **Dashboard.** In the Runs tab, the job cell of a row with an `executor_run_id` gets a small **Report** link that opens in a new tab.

**Deploy order (mandatory).** Run the migration on **each** instance schema (the default one and `personal`) **before** the new backend starts:
```bash
cd ai-backend && go run -mod=mod ./cmd/databasemigration   # with that instance's DB_HOST/DB_PORT/DB_USER/DB_PASSWORD/DB_NAME
```
If the new backend runs first, the `pw_runs` `INSERT` fails. `recordRun` logs the error and carries on, so the job itself does not fail, but runs are missing from the history. The Runs tab also errors, because it selects the column. The migration can run twice safely (`skip-if`). Deploy the executor (the new `EXECUTOR_REPORT_*` keys are optional) together with the backend, then the dashboard.

**Verification.**
*   `go test ./...` passes, including `internal/db` (guarded-entry pin) and `report_view_test.go` (per-run route: latest by id, foreign or bad run ids refused before the executor).
*   The dashboard passes `tsc`, `lint` and `build`.
*   **Not run:** the migration against a MySQL server, and `record_integration_test.go` (it asserts `executor_run_id` and needs `QA_TEST_MYSQL_DSN`). No scratch MySQL was available on the build machine.
