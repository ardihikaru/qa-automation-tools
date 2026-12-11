# ROLE_LOGIN_CREDENTIALS: see and edit the automation repo's per-role login accounts from the dashboard

*   **Author:** (drafted by Claude)
*   **Status:** Rev 2, implemented (not deployed). Rev 1 had one zero-context review round (B=1, M=5, N=8); every finding is resolved in section 11.
*   **Depends on:** [CONFIGURATION_AND_SECRETS.md](CONFIGURATION_AND_SECRETS.md) (configstore, sealing, `realAdmin`, runner env, `withRunnerEnv`), [PRODUCT_REPOS_AUTOMATION_ROLE.md](PRODUCT_REPOS_AUTOMATION_ROLE.md) (`product_repos.is_automation`), [PLAYWRIGHT_EXECUTOR.md](PLAYWRIGHT_EXECUTOR.md) (`params.env`, redaction).

## 1. Problem

The automation repo signs in with one dedicated SUT account per role (`pharmacist`, `ward-nurse`, `admission`, `lab`, …) instead of the shared super-admin. It reads those accounts from a git-ignored file in its checkout, `test-data/private/credentials.<TEST_ENV>.json` (`[{role, username, password}]`). The QA tool cannot show which roles are configured, cannot change them, and does not deliver them to `case_run`: the executor's repo-pool clone has no such file unless someone copies it there by hand, so role specs skip or fail on the QA tool while they pass on a developer machine.

The runner env card (CONFIGURATION_AND_SECRETS.md section 7) already delivers the shared account but has no notion of "a role".

## 2. Goal and non-goals

**Goal.** On the product page, for a product that has an automation repo, an Admin sees the configured role accounts (role, username, "password set") and can add, edit and delete them. Every `case_run` of that product receives them as environment variables; the automation repo reads them before any other source.

**Non-goals.**

*   Creating or cloning the SUT accounts themselves (`scripts/clone-automation-user.mjs` in the automation repo stays the way to do that).
*   Revealing a stored password. As for every secret in this app, a password is write-only.
*   Per-repo storage. Runner env is per product and a product has at most one automation repo (`uq_product_repos_automation`); role credentials follow the same scope.
*   Changing the executor (see section 10 for the rejected alternative).

## 3. Decisions

1.  **Own sealed row.** Scope `product:<id>`, key `role_credentials`, plaintext JSON `{"roles":[{"role","username","password"}]}`, sealed with the existing configstore. A separate row, not extra runner-env variables, so the card has real per-role CRUD and the audit row names the role.
2.  **Delivered as one variable pair per role**, so the executor masks each username and password on its own (a single JSON variable would be masked only as a whole): `QA_ROLE_<ROLE>_USERNAME`, `QA_ROLE_<ROLE>_PASSWORD`, `<ROLE>` = role upper-cased with `-` → `_`.
3.  **Role name** matches `^[a-z0-9]+(-[a-z0-9]+)*$`, at most 30 characters. No `_`, so the mapping is reversible and injective. At most 30 roles.
4.  **Only on top of a usable runner env.** With `params.env` present the executor does not read the host env file (`playwright-executor/src/runs/caseRun.ts:277`) and needs at least one URL in the map. So role variables are added only when the product's runner env is stored **and readable** ("usable"). Otherwise submit emits a `warn` event naming the reason (no value) and sends what it sent before. The card shows this up front (`delivery`, section 4).
5.  **Name reservation, case-sensitive.** The runner env **write path** (`handleRunnerEnv` PUT and import) refuses names starting with `QA_ROLE_` (exact case; Linux env names are case-sensitive). `CheckRunnerName` and `Validate` stay unchanged, so the combined map passes `Validate`. A runner env saved before this change that holds such a name is still delivered; on submit the role variable wins; the card lists those names as `clashes` (= runner-env names starting with `QA_ROLE_`), and the runner env card cannot re-save until the Admin removes them (its 400 names the variable).
6.  **Limits are checked on the combined map** (runner env + role variables) with `RunnerEnv.Validate` (100 variables, 4 KiB per value, 32 KiB total, 48 KiB encoded): at role save (400 naming the limit; with no usable runner env, the role variables alone are checked), and again at submit (if it fails, role variables are dropped with a `warn`). The runner env write path is not blocked by role credentials; instead the role view reports `delivery: "over_limit"` with the message, so the card shows a banner while roles are not delivered.
7.  **Who.** `GET` needs `canReadConfig` (effective Admin or DevOps). POST and PUT need `realAdmin`, configstore enabled, and an automation repo on the product (else `409 no_automation_repo`). DELETE (one role or all) needs `realAdmin` and configstore enabled only, so stale data can always be removed. Submit does not check the automation-repo flag: `case_run` only exists for a product's automation repo anyway.
8.  **Usernames are shown, passwords never.** `GET` returns usernames and `password_set: true` only. No value appears in logs, events, errors or audit rows.
9.  **Optimistic concurrency.** Every write is a read-modify-write of one row, so the view carries `version` (the row's `Meta.Version`), and POST/PUT/DELETE bodies or query (`?version=`) must send it. A new `Store.PutIfVersion(ctx, scope, key, value, version, actor, action, auditKey)` updates `WHERE scope=? AND k=? AND HEX(nonce)=?` inside the transaction (empty version = the row must not exist, plain INSERT); 0 rows → `409 stale` ("reload and retry"). `DeleteIfVersion` likewise.
10. **Value rules.** Username: 1–100 characters, no control characters, no leading/trailing whitespace, not starting with `http://` or `https://` (the executor would treat it as a URL to allow-list). Password: 8–4096 bytes and at least 8 characters (runes; masking counts JS characters, minimum 4), no control characters, no leading/trailing whitespace, not URL-shaped. The literal `__FROM_PASSWORD_MANAGER__` is refused in both fields.
11. **Audit.** Key `role_credentials:<role>`, action `set` for POST/PUT, `clear` for DELETE of one role; DELETE of all: key `role_credentials`, action `clear`.

## 4. API (`internal/api/role_credentials.go`, routed from `products.go` beside `runner-env`)

| Method | Path | Body | Answer |
|---|---|---|---|
| GET | `/api/products/{id}/role-credentials` | — | view |
| POST | `/api/products/{id}/role-credentials` | `{role, username, password, version}` | view; 409 `exists` if the role is there |
| PUT | `/api/products/{id}/role-credentials/{role}` | `{username, password?, version}` (`password` absent/null = keep) | view; 404 if the role is absent |
| DELETE | `/api/products/{id}/role-credentials/{role}?version=` | — | view; deleting the last role deletes the row |
| DELETE | `/api/products/{id}/role-credentials?version=` | — | view; deletes the whole row (also allowed when the row is unreadable, then `version` is not checked) |

Bodies use `decodeStrictJSON` (16 KiB). POST/PUT on an unreadable row → `409 unreadable`. Errors name the role or field, never a value.

View:

```json
{
  "stored": true, "storage_enabled": true, "can_edit": true, "read_only_reason": "",
  "version": "a1b2…", "updated_by": "admin", "updated_at": "2026-12-11T03:00:00Z", "error": "",
  "automation_repo": {"id": 6, "name": "automation"},
  "delivery": "ok", "delivery_message": "",
  "clashes": [],
  "roles": [{"role": "ward-nurse", "username": "AUTO-ward-nurse", "password_set": true,
             "env_username": "QA_ROLE_WARD_NURSE_USERNAME", "env_password": "QA_ROLE_WARD_NURSE_PASSWORD"}]
}
```

`delivery` ∈ `ok` | `no_runner_env` (runner env not stored) | `runner_env_unreadable` | `over_limit` | `none` (no roles). It is computed exactly as submit would decide.

## 5. Executor submit (`withRunnerEnv`)

After building the runner env map (unchanged behaviour when no roles exist): load `role_credentials`. Not stored → done. Unreadable → `warn` "the role credentials stored in the app could not be read (<err>); not sent". Readable but runner env not usable → `warn` "role credentials not sent: the runner env is not stored in the app" (or "…cannot be read"). Else merge (role wins), `Validate`; on error `warn` "role credentials not sent: <limit message>" and keep the runner env map. The shared helper `roleDelivery(ctx, pid)` returns the merged map plus the delivery state, used by both submit and the view. `job_runs.payload` never holds `env`.

## 6. Dashboard

`dashboard/src/views/products/RoleCredentialsCard.tsx`, under `RunnerEnvCard` when `canToggle`.

*   Title "Login credentials", subtitle "automation repo: <name>"; no automation repo → one-line note, the table only if rows exist (delete-only).
*   Banner per `delivery` (not `ok`/`none`) with the reason, and one for `clashes`.
*   Table: role, username, password (`••••••••` / "not set"), env variable names (monospace, small), Edit / Delete.
*   Add / Edit in a modal mounted only while open: role (read-only on edit, validated client-side with the same regex), username, password (`SecretField`; empty on edit = keep). Delete confirms, naming the role. `409 stale` → toast "changed by someone else, reloaded" and reload.
*   Read-only state from `read_only_reason`, like the runner env card. Client calls in `views/settings/api.ts` (same-origin `/api`, `credentials: 'include'`).

## 7. Automation repo (separate PR, automation-test-hisv3)

*   `config/env.ts` exports `roleCredentialsFromEnv()`: scans `process.env` for `^QA_ROLE_([A-Z0-9]+(?:_[A-Z0-9]+)*)_USERNAME$` with a non-empty matching `_PASSWORD`; role = group 1 lower-cased, `_` → `-`. No trimming. Either field equal to `__FROM_PASSWORD_MANAGER__` or empty → that role is not set.
*   Precedence in `src/utils/credentials.ts` `roleCredentials(role)`: **`QA_ROLE_*` → the named env pairs (`HIS_AUTH_*`, `CHARTMGMT_*`, report roles) → the credentials file.** The explicit per-role setting from the QA tool wins everywhere.
*   `src/utils/credential-file.ts` `loadRoleCredentials()`: environment roles first, then file roles not already given (so `configuredRoles()` lists both). Missing file still fine; malformed file still an error.
*   Docs: the doc comments of both files, `test-data/private/README.md`, `env/.env.staging.example` (names only), and `docs/automation-users.md` ("On the QA tool").

## 8. Files changed (qa-automation-tools)

*   `ai-backend/internal/services/configstore/rolecreds.go` (+ test), `store.go` (`PutIfVersion`, `DeleteIfVersion`, + test), `README.md`.
*   `ai-backend/internal/api/role_credentials.go` (+ test), `runner_env.go` (prefix refusal on write; role merge in `withRunnerEnv`), `products.go` (route), `README.md` (route table).
*   `dashboard/src/views/products/RoleCredentialsCard.tsx`, `ProductDetail.tsx`, `views/settings/api.ts`.
*   `docs/designs/CONFIGURATION_AND_SECRETS.md` §7 (one paragraph pointing here), `docs/designs/SITEMAP.md` if it lists designs.

## 9. Tests

*   Go: role-name, value and limit validation; mapping; handler routes and role checks (DevOps reads, impersonated Admin cannot write, no automation repo → POST 409 but DELETE works, PUT without password keeps it, stale version → 409, last role deleted removes the row, unreadable row → POST 409 and DELETE-all works); `withRunnerEnv` merges only with a usable runner env, warns (no value in the text) for unreadable role row / no runner env / over limit; combined map with role variables passes `Validate`; runner env PUT refuses `QA_ROLE_X`, accepts `qa_role_x`.
*   Dashboard: `npx tsc --noEmit`, `npm run build`.
*   Automation repo: `tsc --noEmit`, `eslint`, and a unit check of the env scan (mapping, placeholder, precedence over named env and file).

## 10. Rejected alternative: executor overlay

A new executor param (`params.role_env`, overlaid on either the env file or `params.env`) would deliver roles also to products still on the host env file. Rejected for this change: it touches the executor's validation, redaction and install (a separate approval and redeploy of a systemd unit), while every product meant to use the dashboard already stores its runner env in the app. The `no_runner_env` banner tells the Admin to import the host file into the runner env card first. It can be added later without changing this API.

## 11. Security notes and review resolution

*   Trust model as for the runner env: an Admin can already run specs that read these variables; no API returns a password.
*   Where values go: the child process env; executor events and output tail are masked (every env value of 4+ characters, usernames included, so usernames are masked in output too); the HTML report is withheld by the executor's name gate, which matches `…_PASSWORD`; the parsed `results.json` is returned to the backend unmasked, and the backend drops it (`case_automation.go`, `delete(result, "report")`), keeping counts and a verdict message. A failure message can still carry text a spec printed: a pre-existing gap shared with the runner env, out of scope here.
*   Review round 1: B1 → decision 5 (refusal only on the runner env write path). M1 → this section. M2 → section 7 precedence. M3 → decision 9. M4 → decision 7. M5 → decision 6 + `delivery`. Nits → decisions 5, 10, 11, section 4 (`runner_env_unreadable`, DELETE-all row), section 5 (unreadable warn), section 8, section 10.
