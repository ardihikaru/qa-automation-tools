# MONOREPO_AND_GIT_HOSTS: self-hosted git hosts, a sub_dir for monorepos, and the MOB level

Status: implemented (this PR). Builds on [PRODUCT_REPOS.md](PRODUCT_REPOS.md), [PRODUCT_REPOS_AUTOMATION_ROLE.md](PRODUCT_REPOS_AUTOMATION_ROLE.md), [PRODUCT_KNOWLEDGE_SYNC.md](PRODUCT_KNOWLEDGE_SYNC.md) and [CASE_AUTOMATION.md](CASE_AUTOMATION.md).

## 1. Problem

Some products keep all their code in **one repository on a self-hosted git host** (not GitHub). The automation project (`playwright.config.ts`, `package.json`, `docs/modules`, `docs/test-catalog`, `tests/…`) lives in a subdirectory of that repository, for example `automation/`. The QA tool could not use such a product:

1. `repopool` accepted only `https://github.com/<owner>/<repo>`, cloned with `gh repo clone`, fetched the knowledge mirror from a GitHub URL and authenticated only `github.com`.
2. Every flow assumed the automation project is the root of the automation repo's checkout: the knowledge sync read `docs/` at the root, a case run sent the clone root as `repo_dir`, verify looked for Playwright at the root.
3. Such a product also lists Android (Appium) cases that the executor cannot run; the catalog parser reported their level as unknown.

## 2. Decisions

| # | Decision |
|---|---|
| D1 | GitHub stays the default and keeps its exact behaviour. Extra hosts are an **operator allowlist**, `QA_GIT_HOSTS` (comma-separated hostnames, read once at startup). Empty = GitHub only. |
| D2 | A host's token is `QA_GIT_TOKEN__<SLUG>`, SLUG = the host upper-cased with every character that is not a letter or digit replaced by `_` (`git.example.com` → `QA_GIT_TOKEN__GIT_EXAMPLE_COM`). git gets it through a credential helper that **names the variable**; the value is only in the child's environment, never in argv, git config, logs, errors or the DB. No token = anonymous (public repos). |
| D3 | Repo URL on an allowed host: `https://<host>/<seg>/(<seg>/)*<repo>[.git]`, at least group/repo, at most 8 segments, segments `[A-Za-z0-9_][A-Za-z0-9_.-]*` (no `.`/`..`), no userinfo, port, query, fragment, escapes or trailing slash. The error text stays generic. |
| D4 | `NormalizeRepo` keeps GitHub forms as lower-case `owner/repo`; an allowed host's URL becomes lower-case `host/group/…/repo` (no `.git`), so it can never equal a GitHub repo and origin checks still work. `OwnerAllowed` allows a repo on an allowed host regardless of `REPO_POOL_ALLOWED_OWNERS` (that list names GitHub owners). |
| D5 | Pull requests, auto-merge, PR status and labels need `gh`: they stay **GitHub-only** — except spec merge requests (push and open) on an allowed GitLab host with its write token, see [GITLAB_MERGE_REQUESTS.md](GITLAB_MERGE_REQUESTS.md) and refuse a repo elsewhere with **409** `not_github` ("automation PRs need a GitHub repository…") before any job starts. `Pool.OpenPR` also refuses a worktree whose origin is a remote on another host (`ErrNotGitHub`; a local-path origin, as in tests, is not a host). Clone, fetch, sync, verify, knowledge sync and **case run** work on any allowed host. |
| D6 | New column `product_repos.sub_dir` (`VARCHAR(200) NOT NULL DEFAULT ''`): the automation project's directory inside the checkout. `''` = today's behaviour everywhere. It is validated like `root_dir` (`ValidateRelDir`: relative, safe segments, no `..`, no leading `/` or `.`, no segment ending in `.branches`); leading and trailing `/` are trimmed. |
| D7 | Git operations (clone, fetch, worktrees, commit, push) stay at `root_dir`. Everything that means "the automation project" uses `root_dir/sub_dir`: the case run's `repo_dir`, the Playwright verify check, `node_modules` linking in a case worktree, spec and catalog paths read or written by case create, knowledge publish, the learning loop and the defect push's spec reader. Spec paths in the catalog stay relative to the automation project. |
| D8 | The knowledge sync reads only `sub_dir/` paths whose remainder passes `KeepForSync`, strips the prefix, and parses as before. `kb_syncs.sub_dir` records what was read, and it takes part in "same commit", so changing `sub_dir` forces a re-parse. `source_url` links prefix `sub_dir` and are omitted for a repo that is not on GitHub (hosts differ in their URL layout). |
| D9 | New test level `MOB` (Android/Appium): listed, filtered and counted; **never run or automated**. A run or create of a MOB case answers **409** `not_runnable` ("MOB (mobile) cases are listed only; the executor has no device") before the spec-path check. Epic automation never picks one. The GAOS push sends MOB cases like any other (GAOS accepts the level since v0.73 and never plans one for an automation create; an older GAOS refuses them per case). The parser version moves 4 → 5 so stored catalogs re-parse. |

## 3. Environment

| Variable | Where | Meaning |
|---|---|---|
| `QA_GIT_HOSTS` | `Backend.Products.GitHosts` | Comma-separated hostnames, e.g. `git.example.com`. `github.com` is implicit. Entries with a scheme, port, path or userinfo are ignored (a count is logged). |
| `QA_GIT_TOKEN__<SLUG>` | process env only (secret) | Token for one host, used as the HTTPS password with user `oauth2` (accepted by common self-hosted git servers for personal or project access tokens). Read-only scope is enough for run and sync. |

Both reach the backend container through the compose `env_file` (`.env.prod`); nothing in the compose file lists variables one by one. The image already has `git` (and `gh`). The token values are added to the case-automation redactor and the AI-conversation screen.

## 4. Schema

```sql
ALTER TABLE product_repos ADD COLUMN sub_dir VARCHAR(200) NOT NULL DEFAULT '' AFTER root_dir;  -- skip-if guarded
ALTER TABLE kb_syncs      ADD COLUMN sub_dir VARCHAR(200) NOT NULL DEFAULT '' AFTER branch;    -- skip-if guarded
```

Both are appended to `internal/db/migrations.go` with the `-- skip-if:` column guard and are additive.

## 5. Behaviour per flow

| Flow | GitHub, no sub_dir | Allowed host and/or sub_dir |
|---|---|---|
| Add / edit repo | as before | URL on an allowed host accepted; `sub_dir` in `POST /api/products` `repos[]`, `POST …/repos` and `PUT …/repos/{rid}` (pointer: omitted keeps it, `""` clears it). Changing `sub_dir` clears the repo's verification. Unknown fields are still 400. |
| Clone | `gh repo clone` | `git clone --quiet -- https://<host>/<path>.git <dir>` (allowed host) |
| Branch sync, fetch, push policy | unchanged | unchanged (git only; credentials from the helper) |
| Verify | Playwright at root or one level down | Playwright in `root_dir/sub_dir` (or one level below it); a missing `sub_dir` fails the `playwright` check |
| Knowledge sync | reads `docs/…` | reads `sub_dir/docs/…` etc., keys stripped to `docs/…`; mirror fetch from `https://<host>/<path>.git` |
| Case run | `repo_dir` = clone | `repo_dir` = clone`/sub_dir` (the executor runs `npm ci` / `npx playwright test` there) |
| Case create, epic automation, knowledge publish, learning PR | as before | allowed host: 409 `not_github`. GitHub with `sub_dir`: works; files are read and written under `sub_dir`, committed with repo-relative paths, the case run and the auto-merge content check use `sub_dir`. |
| Knowledge `source_url` | GitHub blob link | GitHub: `sub_dir` prefixed; other host: no link |
| MOB case | — | listed and counted; Run / Create refused (409 `not_runnable`); the dashboard shows "Mobile · listed only" instead of the buttons |

## 6. Stays GitHub-only

Spec merge requests (push of `qa-auto/*` and opening the MR) on an allowed GitLab host are the exception: [GITLAB_MERGE_REQUESTS.md](GITLAB_MERGE_REQUESTS.md). Everything below stays GitHub-only.

`gh pr create`, `gh pr merge --auto` (pinned auto-merge), `gh pr view` (learning loop and publish reconcile), `gh pr edit --add-label`, `gh api` (repo admin, rulesets, required checks). `REPO_POOL_ALLOWED_OWNERS` limits GitHub owners only.

## 7. Test plan

- `repopool`: `ParseGitHosts`/`TokenEnvName`; `ValidateRepoURL`, `RepoHost`, `NormalizeRepo`, `OwnerAllowed` with and without `QA_GIT_HOSTS`; `childEnv` passes the token variable through and the helper names only the variable (the value is not in it); the helper script answers `get` and ignores `store`; `mirrorRemote` for an allowed host; `ReadTree` of a local "self-hosted" origin with an `automation/docs/…` layout, refused once the host leaves the allowlist; `ValidateSubDir`/`ProjectDir`; `VerifyRepoSub` finds Playwright in the sub_dir; `OpenPR` refuses a non-GitHub origin.
- `knowledge`: `SubDirReader` keeps and strips only the project's files and the parse equals a repo of its own; `Levels` has `MOB` and a MOB row parses without a Problem; DB-backed sync with `sub_dir` (source files relative to the project, `kb_syncs.sub_dir` stored, a changed `sub_dir` is not skipped).
- `api`: `validateRepo` sub_dir rules; DB-backed product create/update with an allowed host and `sub_dir` (refused without the allowlist, invalid values 400, unknown field 400, omit keeps, `""` clears); `poolRepo` path mapping; case run payload `repo_dir` ends in the sub_dir; MOB run/create 409 `not_runnable`; create-automation on a non-GitHub repo 409 `not_github` (job layer and HTTP); create-automation on a GitHub monorepo is accepted.
- Dashboard: `tsc --noEmit`, `lint`, `build`.

## 8. Target Files

- `ai-backend/internal/services/repopool/` (`githosts.go` new, `repopool.go`, `mirror.go`, `worktree.go`, `githosts_test.go` new, `README.md`)
- `ai-backend/internal/services/knowledge/` (`sync.go`, `catalog.go`, `testcatalog.go`, `query.go`, `subdir_test.go` new, `README.md`)
- `ai-backend/internal/db/migrations.go`, `ai-backend/internal/models/models.go`, `ai-backend/internal/config/config.go`, `ai-backend/internal/config/README.md`, `ai-backend/cmd/server/main.go`
- `ai-backend/internal/api/` (`product_repos.go`, `products.go`, `case_automation.go`, `spec_auto_merge.go`, `knowledge_publish.go`, `learning_loop.go`, `epic_batches.go`, `service_repos.go`, `monorepo_test.go` new, test fixtures, `README.md`)
- `ai-backend/.env.example`, `deploy/qa-tool/.env.prod.example`, `deploy/qa-tool/README.md`
- `dashboard/src/views/` (`ProductsView.tsx`, `products/{api.ts,ProductDetail.tsx,RepoCard.tsx}`, `knowledge/{CaseAutomation.tsx,TestCasesTab.tsx,pages/TestCasePage.tsx}`)
- `docs/designs/` (this file, `SITEMAP.md`, `PRODUCT_KNOWLEDGE_SYNC.md`, `CASE_AUTOMATION.md`)
