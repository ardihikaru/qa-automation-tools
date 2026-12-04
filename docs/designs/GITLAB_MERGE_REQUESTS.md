# GITLAB_MERGE_REQUESTS: spec merge requests on an allowed self-hosted GitLab host

Status: **Draft — awaiting EGM goldfish review and operator approval.** Builds on
[MONOREPO_AND_GIT_HOSTS.md](MONOREPO_AND_GIT_HOSTS.md) (decisions D1–D9 there),
[PRODUCT_REPOS_AUTOMATION_ROLE.md](PRODUCT_REPOS_AUTOMATION_ROLE.md), [GAOS_RELEASE_B.md](GAOS_RELEASE_B.md),
[CASE_AUTOMATION.md](CASE_AUTOMATION.md) and [CONFIGURATION_AND_SECRETS.md](CONFIGURATION_AND_SECRETS.md).

## 1. Problem

MONOREPO_AND_GIT_HOSTS.md let the QA tool clone, sync, verify and **run** a product whose automation repo lives
on a self-hosted git host. It deliberately kept every pull-request operation GitHub-only (its D5 and §6):

- `Pool.OpenPR` runs `gh pr create` and refuses a worktree whose origin is another host
  (`ai-backend/internal/services/repopool/worktree.go:291-311`, `ErrNotGitHub`, `githosts.go:30`).
- `create-automation` / `update-automation` answer **409 `not_github`** before a job starts
  (`ai-backend/internal/api/case_automation.go:272-273`); so do epic batches (`epic_batches.go:411`) and the
  learning loop (`learning_loop.go:516`).
- `PRStatus` (`prstatus.go:37`, `gh pr view`), `AddLabel` (`prstatus.go:78`, `gh pr edit`), `EnableAutoMerge`,
  `DisableAutoMerge`, `MergePR` (`automerge.go:150-208`, `gh pr merge`) and `PRRepo` (`automerge.go:70`,
  `https://github.com/` only) are GitHub-only.
- `Push` (`worktree.go:278-287`) authenticates through the host's credential helper with the **read** token
  `QA_GIT_TOKEN__<SLUG>` (`githosts.go:108-111`, `repopool.go:360-370`), which MONOREPO_AND_GIT_HOSTS.md §3 says
  only needs read scope.

A GitLab product (a monorepo: application code at the root, automation project in `sub_dir`) therefore cannot
get a spec created: GAOS's e2e build cards for it fail with `not_github`. This design makes the PR-class
operations work on an allowed GitLab host.

## 2. Decisions

| # | Decision |
|---|---|
| G1 | **Forge kinds.** An allowed host (`QA_GIT_HOSTS`) is a GitLab host for PR-class operations. GitHub keeps its exact `gh` behaviour. No other forge type is supported; the host list stays the only allowlist. |
| G2 | **Write token per host.** `QA_GIT_WRITE_TOKEN__<SLUG>` (same SLUG rule as D2 of MONOREPO_AND_GIT_HOSTS.md). A GitLab **project access token**, role **Developer**, scopes **`api`** and **`write_repository`**. The read token `QA_GIT_TOKEN__<SLUG>` stays as it is and keeps serving clone, fetch, sync and run. |
| G3 | **Where the write token is used.** Only by (a) `git push` of a `qa-auto/*` branch, through a write-only credential helper set for that one command, and (b) the GitLab REST v4 calls of §4. Never by clone, fetch, sync or run. |
| G4 | **No write token = no write.** A PR-class action on a GitLab repo whose host has no write token answers **409 `no_write_token`** ("automation merge requests on this host need QA_GIT_WRITE_TOKEN__<SLUG>") **before** a job starts; nothing is pushed. This replaces `not_github` for allowed hosts; `not_github` stays for a repo on no allowed host (cannot happen after validation, kept as a guard). |
| G5 | **Forge-neutral interface.** `repopool.PRForge` with `OpenPR`, `PRStatus`, `AddLabel`, `EnableAutoMerge`, `DisableAutoMerge`, `MergePR`, `PRRepo`; `Pool` dispatches on the PR URL's host (or the worktree origin's host for `OpenPR`): `github.com` → today's `gh` code unchanged, an allowed host → the GitLab client. Callers keep their signatures. |
| G6 | **Merge request shape.** Source `qa-auto/*` (unchanged `validAutoBranch`), target = the repo's default branch as today, **not** a draft (same as `gh pr create` today), `remove_source_branch: true`, title and body neutralised (G8). The returned URL is GitLab's `web_url`: `https://<host>/<group>/…/<project>/-/merge_requests/<iid>`. GAOS already parses that form (GAOS `parsePRURL`, design gitlab-forge §4.1). |
| G7 | **Auto-merge on GitLab is refused, never armed.** The GitHub path arms auto-merge only when rulesets forbid updates and deletions of the automation branch and a fixed required check exists (`spec_auto_merge.go`, GAOS_RELEASE_B.md §4). GitLab CE cannot restrict a branch to the QA tool's identity, so that guarantee cannot hold. `specAutoMerger` answers **`refused:gitlab-no-branch-guard`** for a GitLab PR, before any write; the MR stays open for a person (a refusal never fails the job, as today). `DisableAutoMerge` on GitLab is a no-op that returns nil (nothing can be armed). |
| G8 | **Text neutralisation.** Every title, description and label the QA tool sends to GitLab passes `glSafe`: a line whose first non-space character is `/` gets the prefix `` `​` `` plus a space (GitLab runs quick actions only on lines starting with `/`); every `@` followed by a word character becomes `&#64;`; a closing keyword (`close[sd]?`, `closing`, `fix(es\|ed\|ing)?`, `resolve[sd]?`, `resolving`, `implement(s\|ed\|ing)?`, any case) followed by an issue reference gets a zero-width space before `#` or the project path. |
| G9 | **HTTP client rules.** Base `https://<host>/api/v4`; the host must be in `QA_GIT_HOSTS`; scheme https only; **no redirects** followed; TLS verified (system roots); `PRIVATE-TOKEN` sent only to that host; 30 s timeout per call; responses capped at 1 MiB; project id = URL-escaped `group/…/project` from the normalised repo (`NormalizeRepo`, D4); every path parameter through `url.PathEscape`. Errors carry the HTTP status and a fixed message, never a body or a token. |
| G10 | **Write guard unchanged.** `repoWriteAllowed` (`product_repos.go:47-80`) still decides every op (`RepoOpPush`, `RepoOpOpenPR`, `RepoOpMerge`, `RepoOpAutoMerge`) before any call; on GitLab `RepoOpAutoMerge` is never reached (G7). |

## 3. Environment

| Variable | Where | Meaning |
|---|---|---|
| `QA_GIT_WRITE_TOKEN__<SLUG>` | process env only (secret), `.env.prod` | GitLab project access token, Developer, `api` + `write_repository`. Empty = no PR-class operations on that host (G4). |

Read the same way as the read token (`os.Getenv` at use, no config struct field). Its value joins
`repopool.TokenValues()` (`githosts.go:91`), so the case-automation redactor and the AI-conversation screen mask it
like the read token. Added to `ai-backend/.env.example` and `deploy/qa-tool/.env.prod.example` with an empty value
and a comment; `deploy/qa-tool/README.md` and `CONFIGURATION_AND_SECRETS.md` list it.

**Push credential.** `run` builds the child env (`repopool.go:338-372`). A new `runWrite` variant is used only by
`Push`: for the push's host it sets the credential helper to name `QA_GIT_WRITE_TOKEN__<SLUG>` instead of the
read variable, and passes only that variable. If the write variable is empty, `Push` returns `ErrNoWriteToken`
without running git.

## 4. GitLab mapping (REST v4)

| Operation | Call | Result |
|---|---|---|
| `OpenPR(wt, base, head, title, body)` | `GET /projects/:id/merge_requests?source_branch=<head>&state=opened` first (idempotent re-open after a restart: an existing open MR from that branch is returned); else `POST /projects/:id/merge_requests` `{source_branch, target_branch: base, title, description, remove_source_branch: true}` | `web_url` (validated by `PRRepo`) |
| `PRStatus(url)` | `GET /projects/:id/merge_requests/:iid` | `State` = `OPEN` (opened, locked) / `MERGED` (merged) / `CLOSED` (closed); `MergedAt` = `merged_at`; `MergeCommit` = `merge_commit_sha` ‖ `squash_commit_sha` |
| `AddLabel(url, label)` | `PUT /projects/:id/merge_requests/:iid` `{add_labels}` | label ≤ 50 chars, `[A-Za-z0-9 :._-]` |
| `MergePR(url, sha)` | `PUT /projects/:id/merge_requests/:iid/merge` `{sha, squash: true, should_remove_source_branch: true}` | 200 merged; 405/406/409/422 → error "the merge request cannot be merged now" (head moved, conflicts, or not mergeable); `sha` pins the head like `--match-head-commit` |
| `EnableAutoMerge` | — | refused before the call (G7) |
| `DisableAutoMerge` | — | no-op, nil (G7) |
| `PRRepo(url)` | parse `https://<allowed host>/<path>/-/merge_requests/<iid>` | `(host/path, iid)`; GitHub form unchanged |

The project's `id` is resolved once per call chain from `GET /projects/:urlencoded-path`; the MR's
`target_project_id` must equal it (a fork MR is refused with "merge request is not in the automation repository").

## 5. Behaviour per flow

| Flow | GitHub | Allowed GitLab host, write token set | Allowed GitLab host, no write token |
|---|---|---|---|
| create / update automation (case) | unchanged | push `qa-auto/*`, open MR, GAOS gets the MR URL | 409 `no_write_token` before the job |
| spec auto-merge | unchanged | `refused:gitlab-no-branch-guard`, MR left open | (job never starts) |
| GAOS cancel (`DisableAutoMerge`) | unchanged | no-op | — |
| epic batch, learning loop PR, knowledge publish | unchanged | same as case create (push + MR) | 409 `no_write_token` |
| catalog edit (open + immediate merge) | unchanged | MR, then `MergePR` with sha | 409 `no_write_token` |
| publish reconcile / learning loop status read | `gh pr view` | `PRStatus` via API with the **write** token (it has `api`; the read token may be `read_repository` only) | status read skipped, logged once per repo |
| case run, clone, sync, verify | unchanged | unchanged (read token) | unchanged |

## 6. Tests (all `httptest`, no network)

- `repopool`: `gitlabForge` against a fake GitLab — open (new and existing-open MR), status mapping for each state,
  label, merge with sha (200, 405, 409), fork MR refused, redirect refused, non-https/unknown host refused, a
  response over 1 MiB refused, `PRIVATE-TOKEN` never sent to another host, path escaping of a nested group and a
  branch with `/`; `PRRepo` on both URL forms; `glSafe` table (quick actions incl. indented and in lists,
  mentions, closing keywords); `Push` without a write token runs no git and returns `ErrNoWriteToken`;
  `runWrite`'s helper names the write variable and the value is not in argv or the helper string;
  `TokenValues` includes write tokens.
- `api`: `create-automation` on a GitLab repo → 409 `no_write_token` without a token and accepted with one
  (job layer and HTTP); `specAutoMerger` → `refused:gitlab-no-branch-guard` for a GitLab PR URL before any
  write call; epic batch and learning loop gates likewise.
- Existing GitHub tests unchanged.

## 7. Target Files

- `ai-backend/internal/services/repopool/`: `forge.go` (new: `PRForge`, dispatch), `gitlab.go` (new: client,
  mapping, `glSafe`), `gitlab_test.go` (new), `githosts.go` (write-token name, `TokenValues`), `repopool.go`
  (`runWrite`), `worktree.go` (`Push`, `OpenPR` dispatch), `automerge.go` (`PRRepo`, `MergePR`,
  `EnableAutoMerge`/`DisableAutoMerge` dispatch), `prstatus.go` (`PRStatus`, `AddLabel` dispatch), `README.md`.
- `ai-backend/internal/api/`: `case_automation.go`, `epic_batches.go`, `learning_loop.go`,
  `knowledge_publish.go`, `knowledge_catalog_edit.go` (gate `no_write_token`), `spec_auto_merge.go` (G7),
  `gaos_automation.go` (no change in logic; `DisableAutoMerge` dispatch is in repopool), tests next to them,
  `README.md`.
- `ai-backend/.env.example`, `deploy/qa-tool/.env.prod.example`, `deploy/qa-tool/README.md`.
- `docs/designs/`: this file, `SITEMAP.md`, `MONOREPO_AND_GIT_HOSTS.md` (D5 and §6 now point here),
  `CONFIGURATION_AND_SECRETS.md`.
- No schema change. No dashboard change (the 409 codes are shown as the API's message, as `not_github` is today).

## 8. Operator setup (per GitLab project used as an automation repo)

1. Create a project access token: role **Developer**, scopes **`api`** and **`write_repository`**, with an expiry.
2. Put it in the instance's env file as `QA_GIT_WRITE_TOKEN__<SLUG>` and redeploy that instance (a deploy is a
   separate approval, CLAUDE.md hard rule 8).
3. Keep the default branch protected (merge by Maintainers). `qa-auto/*` stays unprotected, so the token can push it.

## 9. Non-goals

- Auto-merge on GitLab (G7) and any GitLab branch-guard emulation.
- Other forges (Gitea, Bitbucket), GitLab.com specifics, group webhooks.
- Changing how GitHub works, or the read-token flows.

## 10. Risks

- **R1** The write token can push to any unprotected branch and approve MRs (Developer). The code only ever pushes
  `qa-auto/*` (`validAutoBranch`) and never calls approve; text neutralisation (G8) keeps generated text from
  acting. The token's reach beyond that is the operator's protection settings (§8).
- **R2** No auto-merge on GitLab: every spec MR needs a person to merge it. Accepted (G7).
- **R3** A project whose push rules reject the bot's commit email fails the push; the job fails with git's
  sanitized error, as a GitHub push rejection does today.
