# GITLAB_MERGE_REQUESTS: spec merge requests on an allowed self-hosted GitLab host

Status: **In review (rev 2, 2026-12-04).** Rev 1 was reviewed by five EGM goldfish lenses (reports
`GITLAB_MERGE_REQUESTS-review-1-*.md` in `.dev/docs/`, triage in §12). This revision cuts the scope to what GAOS's
e2e build cards need. Final location: `docs/designs/GITLAB_MERGE_REQUESTS.md`, linked from `docs/designs/SITEMAP.md`.
Builds on [MONOREPO_AND_GIT_HOSTS.md](MONOREPO_AND_GIT_HOSTS.md) (D1–D9),
[GAOS_RELEASE_B.md](GAOS_RELEASE_B.md), [CASE_AUTOMATION.md](CASE_AUTOMATION.md) and
[CONFIGURATION_AND_SECRETS.md](CONFIGURATION_AND_SECRETS.md). Links resolve from `docs/designs/`.

## 0. Glossary

- **GAOS**: the external agent orchestrator that asks this tool, through `/api/v1/gaos/…`, to create or update an
  automation spec for a case, and that reads back the pull-request URL (GAOS_RELEASE_B.md, GAOS_AUTOMATION.md).
- **Case**: one test-catalog case of a product (a code such as `TC-AUTH-003`).
- **Spec**: the Playwright spec file the tool writes for a case, committed on a `qa-auto/*` branch and proposed as a
  pull request (CASE_AUTOMATION.md).
- **Epic batch**: one request that creates specs for every eligible case of an epic (EPIC_AUTOMATION.md).
- **PR-class operation**: in this design, exactly two things — `Pool.Push` of a `qa-auto/*` branch and
  `Pool.OpenPR`. Status reads, labels, merges and auto-merge stay GitHub-only (§9).
- **`sub_dir`**: the directory of a monorepo that holds the automation project (`product_repos.sub_dir`,
  MONOREPO_AND_GIT_HOSTS.md D6). This design does not change how paths under it are written.
- **Allowed host**: a hostname in `QA_GIT_HOSTS` (MONOREPO_AND_GIT_HOSTS.md D1).
- **Operator**: the person who configures and deploys an instance of this tool.

## 1. Problem

A product whose automation repo lives on an allowed self-hosted GitLab host can already be cloned, synced and run
(MONOREPO_AND_GIT_HOSTS.md). Creating a spec for it cannot work:

- `create-automation` and `update-automation` answer **409 `not_github`** before a job starts
  (`ai-backend/internal/api/case_automation.go:272-273`); epic batches likewise (`epic_batches.go:410-413`).
- `Pool.OpenPR` refuses an origin on another host (`ai-backend/internal/services/repopool/worktree.go:304-307`,
  `ErrNotGitHub` at `githosts.go:30`) and otherwise runs `gh pr create`.
- `Pool.Push` (`worktree.go:276-287`) authenticates through the host's credential helper
  (`credentialHelper`, `githosts.go:169-171`) with the **read** token named by `TokenEnvName`
  (`githosts.go:86-88`), which MONOREPO_AND_GIT_HOSTS.md §3 scopes to read only.

GAOS's e2e build card for such a product therefore cannot get a spec merge request. GAOS itself already accepts a
GitLab MR URL of the form `https://<host>/<path…>/-/merge_requests/<n>` (GAOS repository,
`docs/designs/gitlab-forge.md` §4.1, `parsePRURL`).

The target instance runs **GitLab CE 19.x**; nothing here relies on an EE feature, so the same rules hold on EE.

## 2. Decisions

| # | Decision |
|---|---|
| G1 | **Scope.** Only Push and OpenPR gain a GitLab path, and only `create-automation`, `update-automation` and epic batches use it. Spec auto-merge on GitLab is refused (G6). Learning loop, knowledge publish, catalog edit, PR status reads and labels stay GitHub-only (§9). |
| G2 | **Dispatch rule.** `RepoHost(url) == "github.com"` → today's code, unchanged. Else the host is in `QA_GIT_HOSTS` → GitLab path. Else → `ErrNotGitHub` (unchanged guard). Every allowed host is treated as GitLab; the gate (G4) confirms it is one, because `/api/v4/projects/:path` must answer. |
| G3 | **Write token per host.** `QA_GIT_WRITE_TOKEN__<SLUG>`, same SLUG rule as `TokenEnvName`. A GitLab access token with role **Developer** (access level ≥ 30), scopes **`api`** and **`write_repository`**. A **project** access token serves one project; a **group** access token serves every project of its group. The read token is unchanged and keeps serving clone, fetch, sync and run. |
| G4 | **One shared gate.** `repopool.PRWriteReady(ctx, repoURL) error` returns: `nil` for a GitHub repo; `ErrNotGitHub` for a repo on no allowed host; `ErrNoWriteToken` when the host's write variable is empty; `ErrWriteTokenRejected` when `GET /api/v4/projects/<escaped path>` with the write token does not answer 200 with `permissions.project_access.access_level` or `permissions.group_access.access_level` ≥ 30; `ErrGitHostUnreachable` on a transport error, timeout or 5xx. A success is cached in memory for 5 minutes per `host/path`; failures are never cached. Used by `case_automation.go` and `epic_batches.go` only, before a job starts. |
| G5 | **Merge request shape.** Source `qa-auto/*` (`validAutoBranch`), target = the `base` the caller passes (the repo's default branch, as today), not a draft, `remove_source_branch: true`, title and description through `glSafe` (G7). The URL returned to the caller is **built by the tool**: `https://<host>/<path>/-/merge_requests/<iid>`, from the configured host, the origin's path and the response's `iid` (GitLab's `web_url` is not trusted, because its host can differ from the configured one). |
| G6 | **Spec auto-merge on GitLab is refused.** GitLab CE cannot reserve `qa-auto/*` for the tool's identity, so the GitHub guarantee (GAOS_RELEASE_B.md §4 checks 8–9) cannot hold. A new check **1a** in that table answers **`refused:gitlab-no-branch-guard`** when the PR URL is not on `github.com`, right after check 1 and before any GAOS call or git read. A refusal never fails the job; the MR stays open for a person. `EnableAutoMerge`, `DisableAutoMerge`, `PRRepo` and `MergePR` are unchanged. |
| G7 | **Text neutralisation.** `glSafe(s string) string` (§4.3) is applied to the MR title and description, and `glSafeCommit` (closing keywords only) to the commit message, whenever the worktree's origin is on an allowed GitLab host. |
| G8 | **Write token storage.** Deploy env only (`.env.prod`), **not** the config store. Reason: the write token is what lets this tool push to a customer's repository. Keeping it out of the admin UI keeps it out of the database and out of the set of values an admin session can change. A rotation is an env edit plus a redeploy, which is a separate approval (CLAUDE.md hard rule 8). The config store's key pattern (`configstore/registry.go:57`) does not match the name, so the store ignores it. |
| G9 | **Write guard unchanged.** `repoWriteAllowed` (`product_repos.go:47-80`) still decides `RepoOpPush` and `RepoOpOpenPR` before every call. |

## 3. Credentials and push

| Variable | Where | Meaning |
|---|---|---|
| `QA_GIT_WRITE_TOKEN__<SLUG>` | deploy env only (secret): `.env.prod` | G3. Empty: G4 answers `ErrNoWriteToken`. |

Code:

```go
// githosts.go
func WriteTokenEnvName(host string) string // "QA_GIT_WRITE_TOKEN__" + the TokenEnvName slug
var (
    ErrNoWriteToken       = errors.New("automation merge requests on this host need its write token")
    ErrWriteTokenRejected = errors.New("the git host refused the write token for this repository")
    ErrGitHostUnreachable = errors.New("the git host could not be reached")
)
```

`TokenValues()` (`githosts.go:91`) also returns the set write-token values, so the case-automation redactor and the
AI-conversation screen mask them as they mask the read token. The startup log (`cmd/server/main.go:124-130`) prints
`write token: set|unset` per host, never the value.

**Finding the origin host without exec.** `originURL(wt string) (string, error)` reads files only:

1. `<wt>/.git` (a file for a worktree: `gitdir: <path>`), then
2. `<gitdir>/commondir` (relative or absolute), then
3. `[remote "origin"] url = …` in `<commondir>/config`.

`originHost(wt)` is `RepoHost(originURL(wt))`. This replaces the `git remote get-url origin` exec in `OpenPR` too.

**Push.** `Pool.Push(ctx, wt, branch)` keeps its signature:

- origin on `github.com` or a local path → `run` exactly as today;
- origin on an allowed host → `runWrite(ctx, wt, host, …"git", "push", …)`; when the write variable is empty it
  returns `ErrNoWriteToken` without running git.

```go
// repopool.go
func runWrite(ctx context.Context, dir string, safeDirs []string, host string, timeout time.Duration, name string, args ...string) (string, error)
```

`runWrite` builds the env with `childEnv(safeDirs...)`, then:

- removes the host's read variable (`TokenEnvName(host)`) and its helper entries;
- appends the write variable `WriteTokenEnvName(host)=<value>`;
- appends two `GIT_CONFIG_*` pairs at the next indexes, and raises `GIT_CONFIG_COUNT` to match:
  - `credential.https://<host>.helper` = `""` (an empty value resets git's helper list for that URL, so a
    `~/.gitconfig` helper cannot answer first);
  - `credential.https://<host>.helper` = `writeCredentialHelper(host)`, which is `credentialHelper` with
    `WriteTokenEnvName(host)` in place of the read variable.

The token value is in the env only, never in argv or the helper string.

## 4. GitLab client

### 4.1 Client rules

```go
// gitlab.go
type glClient struct {
    http *http.Client                         // nil = newGitLabHTTPClient(); tests set it
}
func newGitLabHTTPClient() *http.Client       // the newProbeClient pattern (repopool.go:200-221):
                                               // no redirects (http.ErrUseLastResponse), dial guard, Proxy nil,
                                               // Timeout 30 s
func (c *glClient) do(ctx context.Context, host, token, method, path string, body any, out any) (int, error)
```

`do` checks, **before** using the client:

- `hostAllowed(host)`;
- scheme `https`;
- `path` starts with `/api/v4/`.

It then sets `PRIVATE-TOKEN` (only on that request), reads at most 1 MiB (`io.LimitReader`; more is an error), and
decodes JSON. Errors carry the HTTP status and a fixed message, never a body or a token. The project path is built
from `parseHostURL` segments of the origin URL, with case preserved and `.git` stripped, and goes through
`url.PathEscape` (`/` becomes `%2F`). Branch names are validated by `validAutoBranch` / `ValidateBranch` before use.

**Test hook.** Tests set `glClient.http` to a client whose `Transport` dials the `httptest.NewTLSServer` address for
the allowed test hostname (`git.example.com`) and trusts the server certificate (`RootCAs` from
`server.Certificate()`). The host, scheme and path checks above still run, so they are tested as in production.

### 4.2 Calls

| Operation | Call | Result |
|---|---|---|
| Gate probe (G4) | `GET /api/v4/projects/<escaped path>` with the write token | 200 + access level ≥ 30 → ok, cached 5 min |
| `OpenPR(ctx, wt, base, head, title, body)` on an allowed host | `POST /api/v4/projects/<escaped path>/merge_requests` `{source_branch: head, target_branch: base, title: glSafe(title), description: glSafe(body), remove_source_branch: true}` | 201 → URL per G5 |
| … on **409** "Another open merge request already exists" | `GET /api/v4/projects/<escaped path>/merge_requests?source_branch=<head>&target_branch=<base>&state=opened` | accept exactly one MR with `source_project_id == target_project_id == <project id from the probe>` and `sha ==` the pushed head (`git rev-parse HEAD` in `wt`); anything else → `errMROpenConflict` |

The project id comes from the gate probe's JSON `id` (§4.2 row 1); `OpenPR` repeats the probe when the cache is
empty.

### 4.3 `glSafe` and `glSafeCommit`

Go literals; `zw = "\u200b"` (zero-width space, bytes `E2 80 8B`).

1. **Quick actions.** For each line (split on `"\n"`): if `strings.TrimLeft(line, " \t")` starts with `"/"`, insert
   `zw` immediately before that first `"/"`. GitLab runs a quick action only on a line whose first character is
   `/`.
2. **Mentions.** `regexp.MustCompile("@([A-Za-z0-9_])")` → `"@" + zw + "$1"`.
3. **Closing keywords.**
   `regexp.MustCompile("(?i)\\b(close[sd]?|closing|fix(?:e[sd]|ing)?|resolve[sd]?|resolving|implement(?:s|ed|ing)?)(:?[ \\t]+)((?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]*#[0-9]+|https?://[^\\s]+/-/issues/[0-9]+)")`
   → `"$1$2" + zw + "$3"`.

`glSafe` applies 1, 2 and 3. `glSafeCommit` applies 3 only (quick actions and mentions do nothing in a commit
message; a closing keyword closes an issue when the commit reaches the default branch).

| Input | Output |
|---|---|
| `"/approve"` | `"\u200b/approve"` |
| `"  /merge now"` | `"  \u200b/merge now"` |
| `"a /close b"` | unchanged (not at line start) |
| `"ping @alice"` | `"ping @\u200balice"` |
| `"mail a@b.c"` | `"mail a@\u200bb.c"` |
| `"Closes #12"` | `"Closes \u200b#12"` |
| `"fixes: grp/proj#3"` | `"fixes: \u200bgrp/proj#3"` |
| `"Resolves https://h/g/p/-/issues/9"` | `"Resolves \u200bhttps://h/g/p/-/issues/9"` |
| `"#12 alone"` | unchanged (no keyword; a bare reference only adds a system note, §9) |

A live check after deploy (§8 step 4) confirms that GitLab neither runs nor notifies on the outputs.

## 5. Errors

| Go error | Where | HTTP | JSON `code` | Helper |
|---|---|---|---|---|
| `ErrNotGitHub` | gate, case and epic | 409 | `not_github` | `refuse` / `writeCodedError` (unchanged text `errPRNeedsGitHub`) |
| `ErrNoWriteToken` | gate | 409 | `no_write_token` | same; message names `QA_GIT_WRITE_TOKEN__<SLUG>` |
| `ErrWriteTokenRejected` | gate (401, 403, 404, or level < 30) | 409 | `write_token_rejected` | same; "the write token cannot push to this repository (expired, revoked, wrong project or role)" |
| `ErrGitHostUnreachable` | gate (transport, timeout, 5xx, body > 1 MiB) | 502 | `git_host_unreachable` | same |
| `errMROpenConflict` | `OpenPR` inside a job | — (job fails) | — | job error "an open merge request from this branch is not the tool's" |
| HTTP 401/403 in `OpenPR` | job | — | — | "the git host refused the write token" |
| HTTP 404 | job | — | — | "the automation repository was not found on the git host" |
| HTTP 422, other 4xx | job | — | — | "the git host refused the merge request (<status>)" |
| 5xx, timeout | job | — | — | "the git host could not be reached" |

In `enqueueCaseAction` the gate replaces the `not_github` row of the switch (`case_automation.go:272`): after
`no_repo`, for `action != "run"`. In `epic_batches.go` it replaces the `IsGitHub` block at `:410-413`, after
`no_repo`.

## 6. Tests

Commands (from `ai-backend/`):

```
gofmt -l internal/services/repopool internal/api     # prints nothing
go vet -mod=mod ./internal/services/repopool/... ./internal/api/...
go test -mod=mod ./internal/services/repopool/ -run 'GitLab|WriteToken|PRWriteReady|OriginURL|GlSafe|OpenPRRefusesNonGitHubOrigin'
go test -mod=mod ./internal/api/ -run 'CaseCreateOnNonGitHub|EpicBatchGitLab|SpecAutoMergeGitLab'
go test -mod=mod ./...
```

New, in `repopool/gitlab_test.go`:
- `TestGlSafeGolden`: the §4.3 table.
- `TestGlSafeCommitOnlyKeywords`.
- `TestGitLabClientRefusesRedirect`.
- `TestGitLabClientRefusesUnknownHostAndHTTP`.
- `TestGitLabClientCapsBody`: a body over 1 MiB is refused.
- `TestGitLabClientTokenOnlyToHost`.
- `TestGitLabOpenPRCreates`: body fields, escaped nested path, the URL built per G5.
- `TestGitLabOpenPRReusesOwnOn409`.
- `TestGitLabOpenPRRefusesForkOrOtherSHAOn409`.
- `TestGitLabOpenPRStatusMessages`: 401, 403, 404, 422, 500 and timeout.

New, in `repopool/githosts_test.go`:
- `TestWriteTokenEnvName`.
- `TestTokenValuesIncludesWriteTokens`.
- `TestPRWriteReady`: GitHub, unknown host, no token, rejected (403, level 20), unreachable, ok-then-cached.

New, in `repopool/worktree_test.go`:
- `TestOriginURLFromWorktreeFiles`.
- `TestPushGitLabNoWriteTokenRunsNoGit`.
- `TestRunWriteEnvReplacesReadHelper`: the read variable and its helper are absent; the empty reset entry comes
  first; the token is not in argv.

New, in `api/`:
- `TestEpicBatchGitLabGate` (`epic_batches_test.go`): 409 `no_write_token` without a token; accepted with one, using
  a fake gate.
- `TestSpecAutoMergeGitLabRefusedFirst` (`spec_auto_merge_test.go`): `refused:gitlab-no-branch-guard`, with no GAOS
  call and no git call.

Modified existing tests:
- `api/monorepo_test.go:173-187` becomes `TestCaseCreateOnNonGitHubNeedsWriteToken`: expect 409 `no_write_token`
  and the new message, over the job layer and HTTP.
- `repopool/githosts_test.go:297-310` (`TestOpenPRRefusesNonGitHubOrigin`): an allowed-host origin without a write
  token now gives `ErrNoWriteToken`; a host that is not allowed still gives `ErrNotGitHub`; the
  `remoteOffGitHub` table is unchanged.

All GitLab tests use `httptest` (no network).

## 7. Target Files

`ai-backend/internal/services/repopool/`:
- `gitlab.go` (new): `glClient`, gate probe and cache, `OpenPR` path, `glSafe`, `glSafeCommit`.
- `gitlab_test.go` (new).
- `githosts.go`: `WriteTokenEnvName`, errors, `TokenValues`, `PRWriteReady`.
- `githosts_test.go`.
- `repopool.go`: `runWrite`, `writeCredentialHelper`.
- `worktree.go`: `originURL`, `Push` and `OpenPR` host dispatch, `Commit` applies `glSafeCommit` on a GitLab origin.
- `worktree_test.go`.
- `README.md`.

`ai-backend/internal/api/`:
- `case_automation.go`: the gate row; error codes in the `caseErr.Code` comment at `:216`.
- `epic_batches.go`.
- `spec_auto_merge.go`: check 1a.
- `monorepo_test.go`, `epic_batches_test.go`, `spec_auto_merge_test.go`.
- `README.md`: the `not_github` row and the new codes.

Other ai-backend files:
- `ai-backend/cmd/server/main.go`: startup log line.
- `ai-backend/internal/config/README.md`: env list.
- `ai-backend/.env.example`.

Deploy:
- `deploy/qa-tool/.env.prod.example`.
- `deploy/qa-tool/README.md`.

`docs/designs/`:
- `GITLAB_MERGE_REQUESTS.md` (this file).
- `SITEMAP.md`.
- `MONOREPO_AND_GIT_HOSTS.md`: D5 and §6 point here.
- `GAOS_RELEASE_B.md`: §4 table, check 1a.
- `CONFIGURATION_AND_SECRETS.md`: the write token, deploy env only.

No schema change, no dashboard change, no config-store change.

## 8. Operator setup and verification

1. On the GitLab project used as the automation repo, create a project access token (or a group access token for
   several projects):
   - role **Developer**;
   - scopes **`api`** and **`write_repository`**;
   - with an expiry.
2. Put the token in the instance env file as `QA_GIT_WRITE_TOKEN__<SLUG>` and redeploy that instance (a separate
   approval).
3. Branch and pipeline settings:
   - Keep the default branch protected for Maintainers, for both push and merge. The token cannot merge, and
     nothing here merges.
   - `qa-auto/*` stays unprotected, so the token can push.
   - Keep secret CI/CD variables Protected.
   - Protect tags.
4. Live check:
   - `create-automation` on one case gives an MR from `qa-auto/<case>` with the built URL.
   - An MR title or description containing `/approve`, `@all` and `Closes #1` (from the case title) runs nothing
     and notifies nobody.
   - Without the token, the action answers 409 `no_write_token`.

## 9. Non-goals and what keeps refusing

- **GitLab paths not added:** learning-loop PRs (`learning_loop.go:515`), knowledge publish
  (`knowledge_publish.go:138`) and catalog edit (`knowledge_catalog_edit.go:114`). They keep their `IsGitHub` gates
  and messages, so on GitLab they refuse as today. Catalog edit's immediate merge would also need a token allowed to
  merge into the default branch, which §8 rules out.
- **GitHub-only operations:** `PRStatus`, `LabelPR` (`prstatus.go:66-80`), `MergePR`, `EnableAutoMerge`,
  `DisableAutoMerge` and `PRRepo` (`automerge.go`). No GitLab MR URL reaches them in scope: the publish reconcile
  and the learning loop only read URLs that their own (gated) flows created.
- **GAOS case proposals** accept only GitHub PR URLs (`gaos_case_proposals.go:38,92`). They are unchanged.
- **Auto-merge on GitLab** (G6) and any emulation of a branch guard.
- **Neutralising bare references** (`#n`, `!n`, `~label`): they only add cross-reference system notes.
- **Not supported:**
  - other forges (Gitea, Bitbucket): G4's probe refuses them as rejected or unreachable;
  - GitLab under a relative URL root (`https://host/gitlab/`);
  - the write token in the config store (G8).
- **Unchanged:** how GitHub works, and the read-token flows.

## 10. Risks

- **R1.** The write token can push to any unprotected branch, approve MRs, start pipelines on unprotected refs and
  create unprotected tags (Developer + `api`).
  - The code only pushes `qa-auto/*` (`validAutoBranch`) and calls only the two endpoints of §4.2.
  - `glSafe` keeps generated text from acting.
  - §8 step 3 bounds the rest: a protected default branch, protected variables and protected tags.
- **R2.** Every spec MR on GitLab needs a person to merge it (G6). Accepted.
- **R3.** Token expiry. The gate answers `write_token_rejected` before any work, so an expired token never leaves a
  half-done job.
- **R4.** A project whose push rules reject the commit email (`qa-automation@…`, `worktree.go:271`) fails the push
  with git's sanitized error, as a GitHub rejection does today.
- **R5.** The 5-minute gate cache can let one job start with a token revoked inside that window. The job then fails
  at push with "the git host refused the write token", and nothing is left half-done.

## 11. Changes since rev 1

- **Scope cut** to Push and OpenPR for case and epic flows (G1).
- **Removed:** `PRForge`, `forge.go`, the GitLab `PRStatus`, `LabelPR` and `MergePR`, the GET-first lookup, and the
  no-token status-read logging.
- **Added:**
  - the gate with a token probe (G4);
  - the URL built by the tool (G5);
  - check 1a in GAOS_RELEASE_B.md (G6);
  - exact `glSafe` (§4.3);
  - `runWrite` env (§3);
  - the test hook (§4.1);
  - the error table (§5);
  - test names and commands (§6).
- **Decided:** env-only write token (G8); a project or group token (G3).

## 12. Round 1 triage

Prefixes: **cmp** comprehension, **zo** zoom-out, **des** design, **rd** readiness, **cb** codebase-details. A number
is the finding's number in that report. Severities are as reported.

| Finding | Sev | Disposition | Note |
|---|---|---|---|
| cmp-1 catalog-edit merge vs Developer + protected branch | Blocker | PROPOSE FIX | catalog edit out of scope (§9) |
| cmp-2 GitLab vs allowed-host identification | Major | PROPOSE FIX | G2 dispatch rule; probe confirms GitLab |
| cmp-3 `runWrite` scope for GitHub | Major | PROPOSE FIX | §3: GitHub pushes unchanged |
| cmp-4 undefined terms | Major | PROPOSE FIX | §0 glossary |
| cmp-5 GAOS URL claim unlinked | Major | PROPOSE FIX | §1 cites the GAOS doc and URL form |
| cmp-6 two definitions of project id | Major | PROPOSE FIX | §4.1 escaped path; §4.2 numeric id from the probe |
| cmp-7 quick-action rule vs tests; references; unreadable prefix | Major | PROPOSE FIX | §4.3 exact bytes, golden table, "in lists" dropped |
| cmp-8 squash and `‖` | Major | PROPOSE FIX | `MergePR` out of scope |
| cmp-9 monorepo `sub_dir` | Major | PROPOSE FIX | §0 defines it; write paths unchanged |
| cmp-10 meta references | Nit | PROPOSE FIX | §0 and G8 explain |
| cmp-11 helper wording | Nit | PROPOSE FIX | §3 describes the helper exactly |
| cmp-12 ambiguous §5 cells | Nit | PROPOSE FIX | table removed with the scope cut |
| cmp-13 label validation | Nit | PROPOSE FIX | labels out of scope |
| cmp-14 location | Nit | PROPOSE FIX | status line names the final path |
| cmp-15 test gaps | Nit | PROPOSE FIX | §6 lists every test |
| cmp-16 edition | Nit | PROPOSE FIX | §1 |
| cmp-17 token expiry | Nit | PROPOSE FIX | G4 probe, R3 |
| cmp-18 reuse ignores target | Nit | PROPOSE FIX | §4.2 409 lookup filters target, project and sha |
| zo-1 no spec merge; catalog merge fails | Major | PROPOSE FIX | scope cut |
| zo-2 beyond spec MRs | Major | PROPOSE FIX | G1 |
| zo-3 `PRForge` too wide | Major | PROPOSE FIX | dropped |
| zo-4 extra GitLab calls | Major | PROPOSE FIX | POST first; 409 lookup only |
| zo-5 neutralisation too broad | Nit | DECLINE | mentions and keywords notify or close on GitLab; kept GitLab-only, GitHub unchanged |
| zo-6 reuse client pattern | Nit | PROPOSE FIX | §4.1 uses the `newProbeClient` pattern |
| zo-7 unreachable status-read state | Nit | PROPOSE FIX | removed |
| zo-8 gate in five places | Nit | PROPOSE FIX | `PRWriteReady`, two callers |
| zo-9 accuracy (`LabelPR`, `gaos_automation.go`, links) | Nit | PROPOSE FIX | fixed |
| des-1 catalog-edit merge | Blocker | PROPOSE FIX | scope cut |
| des-2 fork MR adopted by lookup | Blocker | PROPOSE FIX | §4.2: POST first; strict 409 lookup |
| des-3 one token per host vs project token | Major | PROPOSE FIX | G3: project or group token |
| des-4 gate checks presence only | Major | PROPOSE FIX | G4 probe |
| des-5 config store | Major | PROPOSE FIX | G8 env-only, with reason |
| des-6 async mergeability; 429/5xx | Major | PROPOSE FIX | merge out of scope; §5 maps 5xx and timeout |
| des-7 `&#64;` may not stop mentions | Major | PROPOSE FIX | §4.3 uses a ZWSP; §8 live check |
| des-8 `PRRepo` signature | Nit | PROPOSE FIX | unchanged; check 1a precedes it |
| des-9 non-GitLab allowed host | Nit | PROPOSE FIX | G2, G4 probe, §9 |
| des-10 `web_url` host differs | Nit | PROPOSE FIX | G5 builds the URL |
| des-11 project-id derivation and case | Nit | PROPOSE FIX | §4.1 `parseHostURL` segments, case kept |
| des-12 label rules | Nit | PROPOSE FIX | labels out of scope |
| des-13 helper order and `~/.gitconfig` | Nit | PROPOSE FIX | §3 reset entry first |
| des-14 GAOS claims; case proposals | Nit | PROPOSE FIX | §1 link; §9 |
| des-15 status reads, stale records | Nit | PROPOSE FIX | out of scope |
| des-16 relative URL root | Nit | PROPOSE FIX | §9 |
| des-17 R1 understated | Nit | PROPOSE FIX | R1 and §8 step 3 |
| rd-1 catalog-edit merge | Blocker | PROPOSE FIX | scope cut |
| rd-2 `PRForge` undefined | Blocker | PROPOSE FIX | dropped; exact signatures in §3 and §4 |
| rd-3 httptest vs client rules | Major | PROPOSE FIX | §4.1 test hook |
| rd-4 test names and commands; `monorepo_test` | Major | PROPOSE FIX | §6 |
| rd-5 error-code contract | Major | PROPOSE FIX | §5 table and gate placement |
| rd-6 auto-merge refusal placement | Major | PROPOSE FIX | G6 check 1a |
| rd-7 `glSafe` ambiguity; commit messages | Major | PROPOSE FIX | §4.3; `glSafeCommit` |
| rd-8 config store | Major | PROPOSE FIX | G8 |
| rd-9 status skip has no home | Major | PROPOSE FIX | removed |
| rd-10 async merge | Major | PROPOSE FIX | merge out of scope |
| rd-11 `runWrite` env | Major | PROPOSE FIX | §3 |
| rd-12 project path source | Major | PROPOSE FIX | §4.1: origin via `originURL` |
| rd-13 label regex | Nit | PROPOSE FIX | out of scope |
| rd-14 idempotent lookup | Nit | PROPOSE FIX | §4.2 |
| rd-15 case proposals | Nit | PROPOSE FIX | §9 |
| rd-16 location, links, citations | Nit | PROPOSE FIX | fixed |
| cb-1 catalog-edit merge | Blocker | PROPOSE FIX | scope cut |
| cb-2 `AddLabel` → `LabelPR` | Blocker | PROPOSE FIX | name and citation fixed; out of scope |
| cb-3 `PRRepo` caller break | Major | PROPOSE FIX | unchanged |
| cb-4 fork check on itself | Major | PROPOSE FIX | §4.2 |
| cb-5 async merge | Major | PROPOSE FIX | out of scope |
| cb-6 configstore ignored | Major | PROPOSE FIX | G8 |
| cb-7 status-read files missing | Major | PROPOSE FIX | out of scope |
| cb-8 GAOS table order | Major | PROPOSE FIX | check 1a; GAOS_RELEASE_B.md in §7 |
| cb-9 publish and catalog give no code | Nit | PROPOSE FIX | not touched (§9) |
| cb-10 read-token citation | Nit | PROPOSE FIX | `githosts.go:86-88`, `:169-171` |
| cb-11 dropped parameters | Nit | PROPOSE FIX | full signatures |
| cb-12 label rule | Nit | PROPOSE FIX | out of scope |
| cb-13 merge-commit fallback | Nit | PROPOSE FIX | out of scope |
| cb-14 Push without exec; env wording | Nit | PROPOSE FIX | `originURL` from files; `runWrite` |
| cb-15 links | Nit | PROPOSE FIX | fixed |
| cb-16 existing tests change | Nit | PROPOSE FIX | §6 modified tests |
| cb-17 startup log, config docs | Nit | PROPOSE FIX | §3, §7 |
| cb-18 reuse helpers | Nit | PROPOSE FIX | §4.1 reuses `parseHostURL`, `hostAllowed`, `credentialHelper`, validators |
