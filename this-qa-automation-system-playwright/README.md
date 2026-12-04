# QA Automation System - Self-Verification Tests

## Overview

This directory contains Playwright-based tests for verifying the QA Automation System itself. The tests ensure that both the REST API backend ([../ai-backend/README.md](../ai-backend/README.md)) and the Dashboard UI are functioning correctly. The detailed test plan is in [TEST-PLAN.md](./TEST-PLAN.md).

There are 72 tests in 16 spec files (counted with `npx playwright test --list`): 41 API tests under `tests/api/` (Playwright `request` fixture) and 31 dashboard tests under `tests/dashboard/` (Playwright `page` fixture). All of them target **local** services at fixed URLs from `config.ts`. They do not target the deployed QA stack ([../deploy/qa-tool/README.md](../deploy/qa-tool/README.md)).

> **Current drift (read before running):** these tests were written before two
> backend changes and have not been updated:
>
> 1. **AI provider.** The backend now defaults to `AI_PROVIDER=ai-manager`. `/health`
>    (`ai-backend/internal/api/router.go` `serveHealth`) returns
>    `{status, database, ai_provider, ai, minimax}`, and `minimax` is
>    `"configured"` only when the provider is `minimax`. So
>    `tests/api/health.spec.ts` "should show minimax configured" fails on a
>    default (ai-manager) backend.
> 2. **Authentication.** When the backend has a database, `cmd/server/main.go`
>    calls `router.SetAuth(...)`, and every path except `/health` and
>    `/api/auth/login` requires a session cookie (401 otherwise). The dashboard
>    wraps all routes in `ProtectedRoute` and redirects to `/login`. None of the
>    specs log in, so most API and dashboard tests fail against an auth-enabled backend.
>    They only pass against a backend running without auth (no DB, standalone mode).
>    The tests that need DB data (for example `database: 'connected'`) fail in that mode.

## System Under Test

### Backend (REST API)
- **Base URL**: http://localhost:8080 (`config.backendUrl`; backend default `PORT` 8080)
- **Database**: MySQL 8, set via `DB_*` or a MySQL `DATABASE_URL` DSN (`ai-backend/internal/config/config.go` `GetDatabaseURL`). Use a disposable database because the tests write data.
- **AI**: production ai-manager by default (`AI_PROVIDER=ai-manager`). MiniMax direct is the fallback (`AI_PROVIDER=minimax`).

### Dashboard (Web UI)
- **Base URL**: http://localhost:3000 (`config.dashboardUrl`; Vite `VITE_DEV_SERVER_PORT` default 3000)
- **Framework**: React + Vite + Tailwind CSS

## Prerequisites

1. **Backend Running**: Start the AI Backend server. Pass secrets via the environment and never commit them.
   ```bash
   cd ai-backend
   DB_HOST="..." DB_PORT="..." DB_USER="..." DB_PASSWORD="..." DB_NAME="..." \
   AI_MANAGER_LOGIN_ID="..." AI_MANAGER_SECRET_KEY="..." \
   ./server
   # MiniMax fallback instead: AI_PROVIDER=minimax MINIMAX_API_KEY="..." ./server
   ```

2. **Dashboard Running**: Start the dashboard
   ```bash
   cd dashboard
   npm run dev
   ```

3. **Verify Services**:
   ```bash
   # Check backend health
   curl http://localhost:8080/health
   # Returns: {"status":"ok","database":"connected|disconnected","ai_provider":"...","ai":"...","minimax":"configured|not_configured"}

   # Check dashboard
   curl http://localhost:3000
   ```

4. **Browser**: `playwright.config.ts` sets `channel: 'chrome'`, so Google Chrome must be installed. You can also run `npx playwright install chrome`.

## Installation

```bash
cd this-qa-automation-system-playwright
npm install
```

## Running Tests

```bash
# Run all tests
npm test

# Run API tests only
npm run test:api

# Run dashboard tests only
npm run test:dashboard

# Run with headed browser
npm run test:headed

# View HTML report
npm run report
```

Note: `playwright.config.ts` only configures the `list` reporter. `npm run report` (`playwright show-report`) has nothing to show unless you run with `--reporter=html`.

## Interface

- `config.ts` exports `config`:
  - `backendUrl`: `QA_BACKEND_URL` env, default `http://localhost:8080`
  - `impersonator`, `impersonatorPassword`, `impersonationTarget`: `E2E_IMPERSONATOR_USERNAME`, `E2E_IMPERSONATOR_PASSWORD`, `E2E_TARGET_USERNAME`. Used only by `tests/api/impersonation.spec.ts`, which is skipped when they are unset. The impersonator must have role Admin or Service, and the target should be a QA/QC user. That spec, and `tests/dashboard/impersonation.spec.ts` (the picker, banner and Return flow in the UI), log in themselves. `E2E_SCREENSHOT_DIR` saves screenshots of each step. It keeps one `impersonation_audit` row per run, by design; this is an accepted exception to the clean-up rule.
  - `tests/api/history.spec.ts` (RUN_HISTORY.md) checks that `/api/history/*` needs a session, then logs in as the impersonator and reads the builds, runs (and one run's detail) and syncs lists and their 400/404 answers. Read-only. `tests/dashboard/run-history.spec.ts` (needs `QA_USERNAME`/`QA_PASSWORD`) checks the `/qa` redirect, the nav entry, the tabs and the URL state, that every tab asks for 10 rows a page and shows a Product column (hidden on a phone, with no sideways page scroll), that the pager moves to page 2, and that a filter change goes back to page 1; with an approval waiting it opens the Answer dialog and checks that "Needs changes" without a comment is refused before any request (HISTORY_ANSWER.md; writes nothing). `history.spec.ts` also reads `/api/history/approvals` and the builds `approval=open` filter. `tests/dashboard/learning.spec.ts` answers the learning API in the browser and checks the tabs, the approval actions, and that findings and the timeline page 10 at a time.
  - `tests/api/conversations.spec.ts` (AI_CONVERSATIONS.md) checks that `/api/conversations` needs a session, then as the impersonator reads the lists and one conversation (messages for `canVerify` roles, 403 otherwise) and checks the refusals (bad `kind`, an unknown job, prune refused unless an Admin acting as itself). It never archives or prunes. `tests/dashboard/archive.spec.ts` (needs `QA_USERNAME`/`QA_PASSWORD`) opens the Archive page from the nav (the prune button is disabled for non-Admins) and the AI conversations tab.
  - `tests/dashboard/catalog-edit.spec.ts` (CATALOG_EDITING.md, KNOWLEDGE_TRANSLATION.md) logs in as the impersonator, impersonates `E2E_TARGET_USERNAME` (a writer) and works on `QA_PRODUCT_NAME`. By default it is read-only: the local drafts panel shows a publish preview with no blocked draft, and a feature's history dialog opens. Two opt-in flags make **real writes to the product's automation repo**. The spec refuses both when `CI` is set, so never set them in CI or in a scheduled run:
    - `E2E_CATALOG_WRITE=1`: changes `E2E_CATALOG_FEATURE` (default `A01.18`) through the UI. Its status goes to `DEV-DONE` or `IN-PROGRESS` and back, then its notes are typed in Indonesian and restored. That is four pull requests the tool merges. The catalogue file ends byte-identical, but the merged commits stay in the repo and the edits stay in the feature's history. If the run stops half-way, the test puts the feature back by itself: one more `feature_update` with the original values, merged like the others. Only if that also fails does it print the original values for you to save by hand. It refuses a feature whose status is `PROD` or `DEV-DONE`, because the server sets "Status as of" to today on a status change, so that date could not be put back exactly.
    - `E2E_PUBLISH_EPIC=<epic>`: clicks "Publish drafts" for that epic and expects a new `pr_open` publication with a `US-`/`TC-` code for every draft. The pull request is **left open** for review: merge it (the next sync re-keys the drafts) or close it (the next sync makes them drafts again). Use the epic with the fewest drafts.
    - Video recording needs `ffmpeg`. Without it, run with a throw-away config that sets `use.video: 'off'` (see CLAUDE.md).
  - `tests/api/knowledge.spec.ts` (PRODUCT_KNOWLEDGE_SYNC.md) also logs in as the impersonator and reads the SUT knowledge base. Set `E2E_KB_SYNC_AS=<write-role username>` to impersonate that user and run one sync (adds one `kb_syncs` row, kept by design).
  - `dashboardUrl`: `QA_DASHBOARD_URL` env, default `http://localhost:3000`
  - `apiTimeout`: 10000
  - `pageTimeout`: 30000
  - `expectedSkills`: `['max_length', 'required_field', 'data_persistence', 'multi_tab_save']`
- `playwright.config.ts` (`defineConfig`):
  - `testDir: './tests'`, `fullyParallel: false`, `workers: 1`
  - `retries` is 2 on `CI` and 0 otherwise; `forbidOnly` is set on `CI`
  - `timeout: 30000`, `expect.timeout: 5000`
  - `use`: `baseURL: process.env.QA_BACKEND_URL || 'http://localhost:8080'`, `channel: 'chrome'`, `trace: 'on-first-retry'`, `screenshot: 'only-on-failure'`, `video: 'retain-on-failure'`
  - One project, `chromium` (`devices['Desktop Chrome']`)
- `package.json` scripts: `test`, `test:api`, `test:dashboard`, `test:headed`, `report`
- Spec files (`test.describe` suites): see the Test Files Structure below.

## Invariants

- Specs build URLs from `config.backendUrl` / `config.dashboardUrl`, not from the Playwright `baseURL`. To change the target set `QA_BACKEND_URL` / `QA_DASHBOARD_URL` (e.g. both `https://qa-tool.mfardiansyah.id`); note the suite does not log in, so auth-gated routes return 401 against a DB-backed backend.
- Tests run serially (`workers: 1`, `fullyParallel: false`). Mutating API tests (learning) assume they run in file order against shared data.
- Some API tests accept more than one status code because of the environment: `POST /api/learning` accepts `[201, 500]`, `DELETE /api/learning?id=1` accepts `[200, 404]`, and invalid `POST /api/issues` accepts `[201, 400]`.
- Method-not-allowed checks expect `405` for `POST /api/cost/overview` and `POST /api/skills`.
- `tests/api/skills.spec.ts` requires every built-in skill in `config.expectedSkills` to be present and every returned skill to have `is_active === true`.
- In dashboard specs, a "critical" console error is any `console.error` whose text does not contain `favicon`, `404` or `net::ERR`. "fetch from API" tests wait up to 10s for a 200 response from the matching `/api/...` URL.
- No spec logs in (no `/api/auth/login` call, no `storageState`). See the drift note in the Overview.

## Side Effects

- **Writes to the backend database** (the tests are not read-only and do not clean up):
  - `POST /api/learning` inserts a `test_intent` record, and `DELETE /api/learning?id=1` deletes learning record 1 (`tests/api/learning.spec.ts`).
- **The product's automation repo** (`tests/dashboard/catalog-edit.spec.ts`, only with `E2E_CATALOG_WRITE=1` or `E2E_PUBLISH_EPIC`, never in CI): merged catalogue pull requests, or one open drafts pull request. See the Interface.
- **Local disk**: Playwright writes traces, screenshots and videos for failed tests to `test-results/` (ignored).
- **Browser**: launches the system Chrome channel for dashboard specs.

Never point these tests at a shared or production database.

## Test Coverage Summary

### API Tests (48 test cases)

| Spec file | Endpoints exercised | Tests |
|-----------|---------------------|-------|
| `health.spec.ts` | `GET /health` | 3 |
| `skills.spec.ts` | `GET/POST /api/skills`, `GET /api/skills/stats`, `GET /api/skills/logs` (+ `passed`, `skill_id`) | 9 |
| `cost.spec.ts` | `/api/cost/*` (overview, trend, efficiency, by-feature, by-model, recent, filters, gateway). Needs `E2E_IMPERSONATOR_*`; read-only | 7 |
| `learning.spec.ts` | `GET/POST/DELETE /api/learning`, `GET /api/learning/navigation` | 8 |

Not covered by any spec: `/api/auth/*`.

### Dashboard Tests (35 test cases)

| Route | Spec file | Tests |
|-------|-----------|-------|
| `/` (redirect to /products), `/cost`, `/skills` | `navigation.spec.ts` | 5 |
| `/cost` | `cost.spec.ts` (needs `QA_USERNAME`/`QA_PASSWORD`) | 3 |
| `/skills` | `skills.spec.ts` | 6 |
| `/products/:id/knowledge` (drafts panel, Modules/feature pages) | `catalog-edit.spec.ts` (needs `E2E_IMPERSONATOR_*`, `E2E_TARGET_USERNAME`; 2 read-only, 2 opt-in real writes that are refused in CI) | 4 |

Not covered: `/login`, `/navigation`, `/learning` (all present in `dashboard/src/App.tsx`).

## Test Files Structure

```
this-qa-automation-system-playwright/
├── config.ts                    # Test configuration (URLs, timeouts, expected skills)
├── playwright.config.ts         # Playwright config
├── package.json                 # Dependencies and scripts
├── tsconfig.json                # TypeScript config
├── TEST-PLAN.md                 # Detailed test plan
├── tests/
│   ├── api/
│   │   ├── health.spec.ts       # Health
│   │   ├── skills.spec.ts       # Skills & logs
│   │   ├── cost.spec.ts         # Cost analytics
│   │   └── learning.spec.ts     # Learning system
│   └── dashboard/
│       ├── navigation.spec.ts   # Navigation tests
│       ├── cost.spec.ts         # /cost view
│       └── skills.spec.ts       # /skills view
└── test-results/                # Failure artifacts (generated, ignored)
```

## Known Limitations

1. **Missing API Tests**: Some endpoints lack test coverage (see the lists above).
2. **No Authentication Support**: Specs do not log in, but the backend and dashboard now enforce cookie-session auth when a DB is configured (see the drift note).
3. **Stale health assertion**: `health.spec.ts` still expects `minimax: "configured"`. With the default ai-manager provider, `ai_provider` / `ai` would be the right fields to assert.
4. **Hardcoded IDs**: learning `id: 1` must exist for the delete test to be meaningful.

## Maintenance

To add new tests:
1. Create spec file in `tests/api/` or `tests/dashboard/`
2. Follow naming convention: `*.spec.ts`
3. Use existing test patterns (`import { config } from '../../config'`)
4. Update this README and [TEST-PLAN.md](./TEST-PLAN.md) with coverage changes

## Reporting

- Default reporter: `list` (console).
- HTML report: run `npx playwright test --reporter=html`, then `npm run report`.
- Failure artifacts (trace on first retry, screenshot, video): `test-results/`.

## Exit Criteria

- All critical API endpoints return 200
- All dashboard routes load without errors
- No console errors in dashboard
- Response times within acceptable limits

## Verification

- Run: `cd this-qa-automation-system-playwright && npx playwright test` (same as `npm test`)
- API only: `npm run test:api`. Dashboard only: `npm run test:dashboard`.
- Requires a running backend on :8080 and dashboard on :3000 (see Prerequisites and the drift note).

---

**Last Updated**: 2026-11-13
**Total Tests**: 83 (48 API + 35 dashboard)
**Pass Rate**: not re-measured after the ai-manager and auth changes. The previous 100% (83/83) result is from 2026-04-18.

- `tests/dashboard/configuration.spec.ts` (CONFIGURATION_AND_SECRETS.md): needs a real Admin (`QA_USERNAME`/`QA_PASSWORD`) on an instance with `QATOOL_CONFIG_KEY`; skips otherwise. It saves and clears a non-secret (`GAOS_WEB_URL`) and a fake secret (`RESULTS_INGEST_TOKEN`) only when they are not already saved in the app, checks masking and that no response carries the secret, and opens and cancels the restart dialog. The restart itself stays manual.
