# GITLAB_MERGE_REQUESTS: spec merge requests on an allowed self-hosted GitLab host

Status: **Approved (rev 5, 2026-12-04).** The operator delegated the approval ("you do yourselves", 2026-12-04) after
four goldfish rounds; the round-4 report is `GITLAB_MERGE_REQUESTS-review-4-design.md` and its triage is §18.

- Rev 1 was reviewed by five EGM goldfish lenses. The reports are `GITLAB_MERGE_REQUESTS-review-1-*.md` in `.dev/docs/`
  and the triage is in §12.
- Rev 2 was reviewed by three lenses: design, readiness and codebase-details. The reports are
  `GITLAB_MERGE_REQUESTS-review-2-*.md` and the triage is in §15.
- Rev 3 was reviewed by two lenses: design and readiness. The reports are `GITLAB_MERGE_REQUESTS-review-3-*.md` and
  the triage is in §16. The changes are listed in §17.
- Rev 4 was reviewed by the design lens (`GITLAB_MERGE_REQUESTS-review-4-design.md`); triage in §18, changes in §19.
- The final location is `docs/designs/GITLAB_MERGE_REQUESTS.md`, linked from `docs/designs/SITEMAP.md`.
- This design builds on [MONOREPO_AND_GIT_HOSTS.md](MONOREPO_AND_GIT_HOSTS.md) (D1–D9),
  [GAOS_RELEASE_B.md](GAOS_RELEASE_B.md), [CASE_AUTOMATION.md](CASE_AUTOMATION.md) and
  [CONFIGURATION_AND_SECRETS.md](CONFIGURATION_AND_SECRETS.md). Links resolve from `docs/designs/`.

## 0. Glossary

| Term | Meaning |
|---|---|
| **GAOS** | The external agent orchestrator. Through `/api/v1/gaos/…` it asks this tool to create or update an automation spec for a case, then reads back the pull-request URL (GAOS_RELEASE_B.md, GAOS_AUTOMATION.md). |
| **Case** | One test-catalog case of a product, identified by a code such as `TC-AUTH-003`. |
| **Spec** | The Playwright spec file the tool writes for a case. It is committed on a `qa-auto/<code>` branch (`AutoBranch`, `worktree.go:31`) and proposed as a pull request (CASE_AUTOMATION.md). |
| **Epic batch** | One request that creates specs for every eligible case of an epic (EPIC_AUTOMATION.md). |
| **PR-class operation** | In this design, exactly two operations: `Pool.Push` of a `qa-auto/*` branch, and `Pool.OpenPR`. Status reads, labels, merges and auto-merge stay GitHub-only (§9). |
| **`sub_dir`** | The directory of a monorepo that holds the automation project (`product_repos.sub_dir`, MONOREPO_AND_GIT_HOSTS.md D6). This design does not change how paths under it are written. |
| **Allowed host** | A hostname listed in `QA_GIT_HOSTS` (MONOREPO_AND_GIT_HOSTS.md D1). |
| **Operator** | The person who configures and deploys an instance of this tool. |

## 1. Problem

A product whose automation repo lives on an allowed self-hosted GitLab host can already be cloned, synced and run
(MONOREPO_AND_GIT_HOSTS.md). Creating a spec for it does not work:

- `create-automation` and `update-automation` answer **409 `not_github`** before any job starts
  (`ai-backend/internal/api/case_automation.go:272-273`). Epic batches do the same (`epic_batches.go:410-413`).
- `Pool.OpenPR` refuses an origin on any other host (`ai-backend/internal/services/repopool/worktree.go:304-307`,
  `ErrNotGitHub` at `githosts.go:30`). For a GitHub origin it runs `gh pr create`.
- `Pool.Push` (`worktree.go:276-287`) authenticates through the host's credential helper (`credentialHelper`,
  `githosts.go:169-171`) with the **read** token named by `TokenEnvName` (`githosts.go:86-88`).
  MONOREPO_AND_GIT_HOSTS.md §3 says that read scope is enough for run and sync.

As a result, GAOS's e2e build card for such a product cannot get a spec merge request.

GAOS already accepts a GitLab MR URL of the form `https://<host>/<path…>/-/merge_requests/<n>` (GAOS repository,
`docs/designs/gitlab-forge.md` §4.1, `parsePRURL`). It shows any `refused:*` auto-merge token it does not recognise
as text, the same as the existing tokens (GAOS_RELEASE_B.md §4).

The target instance runs **GitLab CE 19.x**. Nothing here relies on an EE feature, so the same rules hold on EE.

## 2. Decisions

| # | Decision |
|---|---|
| G1 | **Scope.** Only Push and OpenPR gain a GitLab path, and only `create-automation`, `update-automation` and epic batches use it. Spec auto-merge on GitLab is refused (G6). Learning loop, knowledge publish, catalog edit, PR status reads and labels stay GitHub-only (§9). |
| G2 | **Dispatch and push target.** One function, `originKind(wt)`, decides the path for Push, OpenPR and Commit (§3.2). It returns `github`, `local`, `gitlab` or `refused`, and it fails closed. Every allowed host is treated as GitLab; the gate probe (G4) confirms it is one. **On the GitLab path the target is `product_repos.repo_url`, never the worktree's origin:** Push pushes to `fetchURL(repoURL)` given explicitly, and OpenPR uses the project id the gate resolved for `repoURL`. The origin is read only as a consistency guard: if `parseHostURL(origin)` and `parseHostURL(repoURL)` differ (host and path segments, compared case-insensitively), the call is refused with `ErrOriginUnsafe`. |
| G3 | **One write token per host.** The token is `QA_GIT_WRITE_TOKEN__<SLUG>`, using the same SLUG rule as `TokenEnvName`. It is a GitLab access token with role **Developer** (effective access level ≥ 30) and scopes **`api`** and **`write_repository`**. **A project access token serves exactly one automation repo on its host.** To serve two automation repos on the same host, use a group access token over their group, which is a wider blast radius (R1). The read token is unchanged and still serves clone, fetch, sync and run. |
| G4 | **One shared gate**, `repopool.PRWriteReady` (§4.4). Its checks: the host is allowed, the write token is set, the project is reachable, the token's effective level on the project is ≥ 30, the project's merge requests are enabled, and the token is active with scopes including `api` and `write_repository`. A success is cached for 5 minutes and a failure for 30 seconds. It also requires the project not archived and its repository not disabled. It is called (a) when the job is enqueued, by `case_automation.go` and `epic_batches.go`, (b) uncached when a person approves the job (§5.3), and (c) uncached at the start of the job's publish step, before Commit (§5.3). |
| G5 | **Merge request shape.** Source branch `qa-auto/*` (`validAutoBranch`). Target branch is the `base` the caller passes, which is the repo's default branch, as today. The MR is not a draft and has `remove_source_branch: true`. Title and description go through `glSafe` (G7). The returned URL is **built by the tool** as `https://<host>/<path>/-/merge_requests/<iid>`, from the host and path of `repoURL` and the response `iid`. GitLab's `web_url` is not used. |
| G6 | **Spec auto-merge on GitLab is refused.** GitLab CE cannot reserve `qa-auto/*` for the tool's identity, so the GitHub guarantee (GAOS_RELEASE_B.md §4 checks 8–9) cannot hold. A new check **1a** in that table answers **`refused:gitlab-no-branch-guard`** when `!repopool.IsGitHub(prURL)`. It sits between `a.on()` and the GAOS call (`spec_auto_merge.go:56-59`). This moves today's later refusal (check 6, `refused:bad-pr-url` from `PRRepo`, `spec_auto_merge.go:87-90`) earlier, before any GAOS call or git read. A refusal never fails the job; the MR stays open for a person to merge. `EnableAutoMerge`, `DisableAutoMerge`, `PRRepo` and `MergePR` are unchanged. |
| G7 | **Text neutralisation.** On a GitLab origin, `glSafe` (§4.5) is applied to the MR title and description, and `glSafeCommit` to the commit message. Each function validates the raw input first, then neutralises it, then clips it. |
| G8 | **Write token storage.** The token lives in the deploy env only (`.env.prod`), **not** in the config store. It is what lets this tool push to a customer's repository; keeping it out of the admin UI keeps it out of the database and out of what an admin session can change. Rotating it means editing the env and redeploying, which needs a separate approval (CLAUDE.md hard rule 8). The config store's key pattern (`ai-backend/internal/services/configstore/registry.go:57`, `^QA_GIT_TOKEN__…`) does not match this name, so the store ignores it. |
| G9 | **Write guard unchanged.** `repoWriteAllowed` (`product_repos.go:47-80`) still decides `RepoOpPush` and `RepoOpOpenPR` before every call. |
| G10 | **TLS trust and git config.** The Go client and `git` both trust the system bundle, which an operator with a private CA extends with `SSL_CERT_FILE`. The Go client cannot turn verification off. Repository config could turn it off for `git` or reroute a push (`http.sslVerify`, `http.<url>.sslVerify`, `http.sslCAInfo`, `http.proxy`, `http.curloptResolve`, `insteadOf`), and code run by `npm ci` in the pool clone can write that config **at any moment**, including between a check and the push. So the write-token push **never lets git read the clone's config**: `runWrite` (§3.3) pushes from a private, tool-owned temporary `GIT_DIR` whose config the tool writes itself, with global and system config ignored. The allow-list over the clone's config (§3.2) stays as defence in depth: a clone whose config was tampered with is refused and reported instead of being used. |

## 3. Credentials, origin and push

### 3.1 Variables and errors

| Variable | Where | Meaning |
|---|---|---|
| `QA_GIT_WRITE_TOKEN__<SLUG>` | deploy env only (secret), in `.env.prod` | G3. When it is empty, G4 answers `ErrNoWriteToken`. |

```go
// githosts.go
func WriteTokenEnvName(host string) string // "QA_GIT_WRITE_TOKEN__" + the TokenEnvName slug
```

The error values are listed in §5.1. `TokenValues()` (`githosts.go:91`) now also returns the write-token values that
are set. Both the case-automation redactor and the AI-conversation screen therefore mask them, as they already mask
the read token (`cmd/server/main.go:146-157`).

The startup loop at `cmd/server/main.go:124-130` gains one line per host, right after the existing one:

```go
log.Printf("   Git host %s write: %s=%s", h, repopool.WriteTokenEnvName(h), wstate) // wstate: "token set" | "unset"
```

### 3.2 `originKind` and the config reader: reading git config without exec

```go
// worktree.go
type originKind int
const (originGitHub originKind = iota; originLocal; originGitLab; originRefused)
var ErrNoOrigin     = errors.New("the worktree has no origin remote")
var ErrOriginUnsafe = errors.New("the worktree's git config is not safe for a write-token push")
type gitConfig struct{ entries []gitConfigEntry }              // in file order
type gitConfigEntry struct{ section, subsection, key, value string } // section and key lower-cased; subsection as written
func readWorktreeConfig(wt string) (shared, perWorktree *gitConfig, err error)
func originURL(wt string) (string, error)
func originKind(wt string) (kind originKind, host string, err error)
```

Every file read goes through `readRegular` (`repopool.go:423`), which refuses symlinks and caps the size at 1 MiB.

**Finding the files.**

1. **The git directory.** `<wt>/.git` is either a directory or a file.
   - If it is a directory, it is the git directory.
   - If it is a file, its single line `gitdir: <p>` names the git directory. A relative `<p>` is resolved against `wt`.
2. **The common directory.** If `<gitdir>/commondir` exists, its single line names the common directory. A relative
   value is resolved against `<gitdir>`. If it does not exist, the common directory is `<gitdir>`.
3. **The files.** The shared config is `<commondir>/config`. The per-worktree config is `<gitdir>/config.worktree`,
   read only when it exists. A missing shared config is `ErrNoOrigin`.

**Parser grammar** (one pass per file, line by line, no exec):

| Line, after trimming spaces and tabs | Meaning |
|---|---|
| empty | ignored |
| starts with `#` or `;` | comment, ignored |
| `[name]` | section `name`, no subsection. `name` is `[A-Za-z0-9.-]+`, lower-cased. |
| `[name "sub"]` | section `name`, subsection `sub`. Inside `sub`, only `\"` and `\\` escapes are accepted, and the subsection keeps its case. |
| `key = value`, `key=value` or a bare `key` (value `true`) | `key` is `[A-Za-z][A-Za-z0-9-]*`, lower-cased. The value is trimmed. A value in double quotes has its quotes removed, and inside them only `\"`, `\\`, `\n` and `\t` escapes are accepted. A `#` or `;` outside quotes starts an inline comment. |
| a line ending in `\` (a continuation), a key outside any section, or anything else | parse error, mapped to `ErrOriginUnsafe` |

**`originURL`** returns the `url` of the single `[remote "origin"]` section of the shared config. It refuses with
`ErrOriginUnsafe` when there is more than one `[remote "origin"]` section or more than one `url` key in it. A missing
section or `url` is `ErrNoOrigin`.

**`originKind`** runs after the existing argument checks of Push, OpenPR and Commit (`checkWorktree`, branch and title
validation), so the errors today's tests expect (`worktree_test.go:132-147`) are unchanged. The first matching row
applies:

| Condition (in order) | Kind | Effect |
|---|---|---|
| the reader or `originURL` returned an error | — | Push, OpenPR and Commit return that error (fail closed; nothing falls through to `gh`) |
| `IsGitHub(url)` | `github` | today's code, unchanged |
| `!remoteOffGitHub(url)` (a local path) | `local` | today's code, unchanged |
| `https://` URL whose host passes `hostAllowed` **and** `parseHostURL(url)` succeeds | `gitlab` | GitLab path; `host` is set |
| anything else (an ssh/scp form on an allowed host, a host that is not allowed, an https URL `parseHostURL` rejects) | `refused` | `ErrNotGitHub`, no git run |

The `git remote get-url origin` exec in `OpenPR` (`worktree.go:305`) is replaced by `originKind`.

**The tool's own push marker.** `SetPushPolicy` writes `remote.origin.pushurl=DISABLED` (`repopool.go:709,732`).
That value is recognised as the tool's own marker: on the `github` and `local` paths nothing changes (today's push
fails as it does now, and `repoWriteAllowed` refuses first). On the `gitlab` path it is allowed by the allow-list below,
and it never matters, because `runWrite` pushes to an explicit URL, not to the `origin` remote name.

**Allow-list for a write-token push.** `runWrite` reads both configs and refuses with `ErrOriginUnsafe`, running no
git, unless **every** entry is one of these:

| Section | Allowed keys |
|---|---|
| `core` | `repositoryformatversion`, `filemode`, `bare`, `logallrefupdates`, `ignorecase`, `precomposeunicode`, `symlinks` (any other `core` key is refused) |
| `remote` subsection `origin` | `url` (exactly one), `fetch`, and `pushurl` only with the value `DISABLED` |
| `branch` (any subsection) | `remote`, `merge`, `rebase` |
| `extensions` | `worktreeconfig` |

Anything else is refused, including every `url.*`, `http.*`, `credential.*`, `include`/`includeIf`, `remote.*`
other than `origin`, and a `remote.origin.pushurl` with another value. The check runs on the GitLab path only; the
GitHub and local paths read no config beyond `originURL`.

### 3.3 Push and `runWrite`

The `poolRepo` adapter (`case_automation.go:914-935`) already holds the product repo. Two new `Pool` methods take the
repo URL; the existing methods keep their signatures and their callers:

```go
// worktree.go
func (p *Pool) PushRepo(ctx context.Context, wt, branch, repoURL string) error                       // repoURL: product_repos.repo_url
func (p *Pool) OpenPRRepo(ctx context.Context, wt, base, head, title, body, repoURL string) (string, error)
func (p *Pool) Push(ctx context.Context, wt, branch string) error                                     // = PushRepo(ctx, wt, branch, "")
func (p *Pool) OpenPR(ctx context.Context, wt, base, head, title, body string) (string, error)        // = OpenPRRepo(…, "")
func (p *Pool) Commit(ctx context.Context, wt, message string) error                                  // unchanged
```

Only `poolRepo.Push` and `poolRepo.OpenPR` (`case_automation.go:918-935`) switch to `PushRepo`/`OpenPRRepo`, passing
`p.repo.RepoURL`; `caseauto.RepoOps` is unchanged. The other callers (knowledge publish `knowledge_publish.go:448,458`,
catalog edit `knowledge_catalog_edit.go:365,374`, learning loop `learning_loop.go:973,976`) keep `Push`/`OpenPR`, and
their `IsGitHub` gates run first (§9). An empty `repoURL` on a `gitlab` origin is refused with `ErrOriginUnsafe`, so
no GitLab push can happen without the product repo URL.

`Pool.PushRepo` branches on `originKind`:

- **`github` or `local`:** `run`, exactly as today. `repoURL` is ignored.
- **`gitlab`:** if `parseHostURL(repoURL)` fails, refuse with `ErrOriginUnsafe` **before** `fetchURL` is called
  (`fetchURL` falls back to a GitHub URL for anything it cannot parse). If `parseHostURL(origin)` and
  `parseHostURL(repoURL)` differ (host and every path segment, compared case-insensitively), refuse with
  `ErrOriginUnsafe`. If the host's write variable is empty, return `ErrNoWriteToken`. Otherwise run the allow-list
  check (§3.2), read `HeadSHA`, and call `runWrite(ctx, wt, host, fetchURL(repoURL), sha, branch)`.
- **`refused`:** `ErrNotGitHub`.

```go
// repopool.go
func runEnv(ctx context.Context, dir string, env []string, timeout time.Duration, name string, args ...string) (string, error)
func run(ctx context.Context, dir string, safeDirs []string, timeout time.Duration, name string, args ...string) (string, error) // = runEnv(ctx, dir, childEnv(safeDirs...), …)
func credentialHelper(host, varName string) string // the existing helper, naming varName (read: TokenEnvName(host))
func writeEnv(host, gitDir string) []string         // the minimal push environment, below
func runWrite(ctx context.Context, wt, host, pushURL, sha, branch string) (string, error)
```

**`run` and `runEnv`.** `runEnv` holds today's `run` body (`repopool.go:384-415`): the process-group kill, the
timeout and the output truncation. `run` becomes a one-line wrapper around it. `childEnv` is unchanged.

**`runWrite` pushes from a private git directory.** It never runs git against the clone, so nothing the clone's
config says applies:

1. `os.MkdirTemp("", "qa-push-")`, mode `0700`, removed with `os.RemoveAll` when `runWrite` returns.
2. Inside it, the tool writes the files of a bare repository itself, with no `git init` and no templates (so no
   hooks): `HEAD` (`ref: refs/heads/main`), empty `refs/heads/` and `refs/tags/` directories, `objects/info/alternates`
   naming the clone's object store (`<commondir>/objects`, found by the §3.2 reader), and `config`:

   ```
   [core]
   	repositoryformatversion = 0
   	bare = true
   [http]
   	sslVerify = true
   	followRedirects = false
   	proxy =
   [credential "https://<host>"]
   	helper =
   	helper = <credentialHelper(host, WriteTokenEnvName(host))>
   ```
3. It runs, with `writeEnv(host, gitDir)`, a 120-second timeout, and `dir` = the temp directory:

   ```
   git -c core.hooksPath=/dev/null push --no-verify <pushURL> <sha>:refs/heads/<branch>
   ```

**`writeEnv`** is a fresh list, not built from `childEnv`: `PATH`, `HOME` (unused: global config is off),
`GIT_DIR=<gitDir>`, `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`, `LC_ALL=C`, and
`WriteTokenEnvName(host)=<value>`. No `GIT_CONFIG_*` pairs, no `GH_TOKEN`, no read tokens. The token value appears only
in the environment, never in argv, in the config file or in the helper string.

`<pushURL>` is `fetchURL(repoURL)` (credentials are never in it). `<sha>` is `Pool.HeadSHA(ctx, wt)`, read before
`runWrite` and validated with `shaHexRe`. Pushing a SHA that the remote branch already holds is a no-op that succeeds
(publish is idempotent, §3.4). Because git reads only the temp `config`, a value planted in the clone's config, even
after the allow-list check ran, is never used.

**When the push is rejected.** Git's combined output (English, `LC_ALL=C`) is matched in this order; the first match
wins:

| # | Output contains | Result |
|---|---|---|
| 1 | `[remote rejected]` and `protected branch` | `ErrWriteTokenRejected` (someone protected `qa-auto/*`) |
| 2 | `! [rejected]` (non-fast-forward or fetch first) | `ErrBranchExists` |
| 3 | `HTTP Basic: Access denied`, `Authentication failed` or a match of `returned error: 40[13]` | `ErrWriteTokenRejected` |
| 4 | anything else (including other `[remote rejected]`, such as a file over the size limit) | today's sanitised `runError` |

Each result is wrapped in a `HostError` (§5.1) carrying the host and the branch.

### 3.4 Commit

`Pool.Commit` (`worktree.go:258-275`, `Commit(ctx, wt, message, paths)`) keeps its arguments, and still validates the
raw message (non-empty, ≤ 500 bytes). On a `gitlab` origin it then applies `glSafeCommit` and clips the result to 500
bytes on a rune boundary before `git commit`. Hooks are already off (`worktree.go:270-272`).

**Idempotent publish on the GitLab path.** After `git add`, if `git diff --cached --quiet` reports no change **and**
`git log -1 --format=%s` equals the neutralised message, HEAD already holds exactly the approved file from an earlier
attempt: Commit returns `nil` without committing. The push of the same SHA is then a no-op (§3.3), and `OpenPR`'s 409
or lookup path adopts the MR the earlier attempt opened (§4.2). A retried publish therefore never needs the work redone.

## 4. GitLab client and gate

### 4.1 Client

```go
// gitlab.go
type glClient struct {
    dial    func(ctx context.Context, network, addr string) (net.Conn, error) // nil = net.Dialer; tests inject
    rootCAs *x509.CertPool                                                  // nil = system roots; tests inject
}
var gl = &glClient{}
func (c *glClient) httpClient(timeout time.Duration) *http.Client
func (c *glClient) do(ctx context.Context, host, token, method, rawPath, rawQuery string, body, out any) (int, error)
```

**`httpClient` is the production client** and is the same in tests. It follows the `newProbeClient` pattern
(`repopool.go:200-221`):

- `CheckRedirect` returns `http.ErrUseLastResponse`, so a 3xx is never followed.
- `Proxy: nil`.
- `TLSClientConfig{RootCAs: c.rootCAs}` (system roots when nil).
- `DialContext: c.dial` when it is set.
- The given `Timeout`.

Tests only replace `dial`, pointing it at the `httptest.NewTLSServer` address, and `rootCAs`, set from
`server.Certificate()`. The redirect, proxy and timeout policy is therefore the one production uses. Test hostname:
`example.com`, which the httptest certificate names. Tests call `withGitHosts(t, "example.com")`.

**What `do` does,** in order:

1. Before any request it checks `hostAllowed(host)`, that the request is `https`, and that `rawPath` starts with
   `/api/v4/`.
2. It builds the URL as `&url.URL{Scheme: "https", Host: host, Path: unescaped, RawPath: rawPath, RawQuery:
   rawQuery}`, so `%2F` stays on the wire.
3. It sets `PRIVATE-TOKEN` on that request only.
4. It reads at most 1 MiB through `io.LimitReader`; more is an error.
5. It decodes the JSON.

Errors carry the status and a fixed text, never a body or a token.

**Project path.** It comes from the `parseHostURL` segments of `product_repos.repo_url` (G2), with case preserved
and `.git` stripped, and is escaped with `url.PathEscape` (`/` becomes `%2F`). Branch names
are validated by `validAutoBranch` and `ValidateBranch` before use.

**JSON shapes:**

```go
type glUser    struct{ ID int64 `json:"id"` }
type glMember  struct{ AccessLevel int `json:"access_level"`; State string `json:"state"` }
type glProject struct{
    ID int64 `json:"id"`; Archived bool `json:"archived"`
    MergeRequestsAccessLevel string `json:"merge_requests_access_level"`; RepositoryAccessLevel string `json:"repository_access_level"`
    AutocloseReferencedIssues bool `json:"autoclose_referenced_issues"`
}
type glTokenSelf struct{ Active bool `json:"active"`; Revoked bool `json:"revoked"`; Scopes []string `json:"scopes"`; ExpiresAt string `json:"expires_at"` }
type glMR struct {
    IID int64 `json:"iid"`; SourceProjectID int64 `json:"source_project_id"`; TargetProjectID int64 `json:"target_project_id"`
    SourceBranch string `json:"source_branch"`; TargetBranch string `json:"target_branch"`
    Author struct{ ID int64 `json:"id"` } `json:"author"`
}
type glBranch struct{ Commit struct{ ID string `json:"id"` } `json:"commit"` }
```

### 4.2 Calls

The gate probe (§4.4) runs these calls in order, all with the write token:

| # | Call | Requirement | On failure |
|---|---|---|---|
| 1 | `GET /api/v4/personal_access_tokens/self` | `active && !revoked`, and `scopes` contains both `api` and `write_repository` | `ErrWriteTokenRejected` |
| 2 | `GET /api/v4/user` | — | gives the token user's `id` for call 4 |
| 3 | `GET /api/v4/projects/<escaped path>` | 200; `archived == false`; `repository_access_level != "disabled"`; `merge_requests_access_level != "disabled"` | gives the project `id`. If `autoclose_referenced_issues` is `true`, log once a day per project `git host <h>: project <path> auto-closes referenced issues; turn it off (§8 step 3)`; this is a warning, not a refusal |
| 4 | `GET /api/v4/projects/<id>/members/all/<user id>` | 200; `access_level >= 30`; `state == "active"` | `ErrWriteTokenRejected` |

Call 1 works for project and group access tokens. Call 4 gives the **effective** level, including membership
inherited from parent groups. The `expires_at` value from call 1 is logged once a day per host, as `git host <h>:
write token expires <date>`.

`OpenPRRepo(ctx, wt, base, head, title, body, repoURL)` on a `gitlab` origin:

1. **Guard and ids.** The origin/`repoURL` consistency check of §3.3. Then `gitlabProjectID(ctx, repoURL)` (§4.4),
   which returns the project `id` and the token user's `id` from the gate cache, or runs the cached gate probe on a
   miss.
2. **Validate, neutralise, clip.**
   - The raw title is validated as today: non-empty, ≤ 250 characters. The leading `-` rule exists only for `gh`
     argv and is not applied on GitLab.
   - Then `t := clip(glSafe(title), 255)` and `d := glSafe(body)`.
3. **Create.** `POST /api/v4/projects/<id>/merge_requests` with `{source_branch: head, target_branch: base, title: t,
   description: d, remove_source_branch: true}`, with a 30-second client. A 201 returns the URL per G5.
4. **Lookup** (only where the table below says so; an adopted MR after a timeout or 5xx is also updated with the PUT
   of the 409 row). `GET
   /api/v4/projects/<id>/merge_requests?state=opened&source_branch=<head>&target_branch=<base>` (query built with
   `url.Values`) and `GET /api/v4/projects/<id>/repository/branches/<escaped head>`, each with a 10-second client. An
   MR **matches** when all hold:
   - `source_project_id == target_project_id == id`;
   - `author.id` equals the token user's id (G2: only the tool's own MR is adopted);
   - the branch's `commit.id` equals the pushed head (`Pool.HeadSHA(ctx, wt)`, `automerge.go:18`). Comparing against
     the branch, which the tool's own push just set, avoids GitLab's asynchronous refresh of the MR `sha`.

**Outcome table** (POST result × lookup result):

| POST result | Lookup | Result |
|---|---|---|
| 201 | not run | the built URL |
| 409 | exactly one matching MR | adopt it: `PUT /api/v4/projects/<id>/merge_requests/<iid>` with the current `title` and `description` (both through `glSafe`), so the MR shows this run's text; then the built URL for its `iid`. A failed PUT is logged and does not fail the job. |
| 409 | none, or one that does not match, or several | `ErrMROpenConflict` |
| timeout, 5xx or transport error | attempts every 5 seconds until **70 seconds after the POST was sent** (beyond GitLab's 60-second request timeout, so an MR the server finishes late is still found); stop at the first attempt that finds a matching MR | that MR's URL |
| timeout, 5xx or transport error | all attempts find nothing | `ErrGitHostUnreachable`, naming the branch and saying a merge request may have been created |
| timeout, 5xx or transport error | an MR exists but does not match | `ErrMROpenConflict` |
| any | the lookup call itself fails | the §4.3 mapping of the lookup's own answer (`ErrGitHostUnreachable`, `ErrGitHostRedirected` or `ErrWriteTokenRejected`), naming the branch |
| 3xx | not run | `ErrGitHostRedirected` |
| 401, 403, 404 | not run | `ErrWriteTokenRejected` |
| 422 or other 4xx | not run | `ErrMRRefused` with the status |

Every job error from `OpenPR` is a `HostError` (§5.1) carrying the host, `qa-auto/<code>` and, for `ErrMRRefused`, the
status.

### 4.3 Status mapping (both the gate and `OpenPR`)

| GitLab answer | Gate result | `OpenPR` (in a job) |
|---|---|---|
| 200/201 as required | ok | ok |
| 401, 403, 404, level/scope/state check failed | `ErrWriteTokenRejected` | `ErrWriteTokenRejected` |
| MR feature disabled | `ErrWriteTokenRejected` (reason "merge requests are disabled for this project") | — |
| 3xx | `ErrGitHostRedirected` | `ErrGitHostRedirected` |
| 409 on POST | — | the outcome table (§4.2) |
| 422 or other 4xx | `ErrWriteTokenRejected` | `ErrMRRefused` |
| 429, 5xx, transport error, timeout, body > 1 MiB, malformed JSON on a 2xx | `ErrGitHostUnreachable` | `ErrGitHostUnreachable` (for a POST, after the lookup attempts in §4.2) |
| project archived or repository disabled | `ErrWriteTokenRejected` (reason "the project is archived or its repository is disabled") | — |

### 4.4 Gate

```go
// githosts.go
type gateEntry struct{ projectID, userID int64; err error; at time.Time }
var gateCache sync.Map            // key: strings.ToLower(host) + "/" + strings.Join(segs, "/") from parseHostURL, case-insensitive
var now = time.Now                // tests override
func PRWriteReady(ctx context.Context, repoURL string) error          // cached
func PRWriteReadyFresh(ctx context.Context, repoURL string) error     // skips the cache, then stores
func gitlabProjectID(ctx context.Context, repoURL string) (projectID, userID int64, err error) // cache, else the probe
func resetGateCache(t testing.TB)                                                            // gitlab_test.go only: clears gateCache, restores now
```

**`PRWriteReady` returns:**

- `nil` for a GitHub repo;
- `ErrNotGitHub` for a repo on no allowed host;
- `ErrNoWriteToken` when the host's write variable is empty;
- otherwise, the probe result (§4.2).

**Caching.** A success is kept for 5 minutes, with the project id and the token user's id. A failure is kept for 30
seconds, so an epic batch hits a revoked token or an outage at most once every 30 seconds. Expiry is judged with
`now()`. **A failure caused by the caller's own context is never cached**: when `ctx.Err() != nil` after the probe,
the error is returned and nothing is stored.

**Timeout.** The probe runs under `context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)`, with a 10-second
client, so a caller that disconnects does not turn into a cached `ErrGitHostUnreachable` for everyone.

**API seam.** `Router` gains a field:

```go
prWriteReady func(ctx context.Context, repoURL string, fresh bool) error // nil = repopool.PRWriteReady / PRWriteReadyFresh
```

Tests set it, so no API test makes a network call.

### 4.5 `glSafe` and `glSafeCommit`

The rules are written as Go literals, with `zw = "​"` (zero-width space, bytes `E2 80 8B`).

**Order of work.** Validate the raw input as today first, then neutralise it, then clip it:

| Where | Clip |
|---|---|
| title | 255 bytes |
| commit message | 500 bytes |
| description | none |

`clip(s, n)` cuts `s` to at most `n` bytes on a rune boundary.

**The rules:**

1. **Quick actions.** Split on `"\n"`. For each line, if `strings.TrimLeft(line, " \t")` starts with `"/"`, insert
   `zw` immediately before that first `"/"`. GitLab runs a quick action only on a line whose first non-blank
   character is `/`. This also covers list items: `"- /close"` does not start with `/`, so it is left alone and does
   nothing.
2. **Mentions.** Replace `regexp.MustCompile("@([A-Za-z0-9_])")` with `"@" + zw + "$1"`.
3. **Closing keywords.** Break the keyword itself, so that no reference grammar matters. That covers lists
   (`Closes #1, #2 and #3`), the optional `issue`/`issues` word, URLs (`/-/issues/`, `/issues/`, `/-/work_items/`)
   and Jira keys:
   - Match `regexp.MustCompile("(?i)\\b(clos|fix|resolv|implement)(e[sd]?|es|ing|ed|s)?\\b")`.
   - Replace with `"${1}" + zw + "${2}"` only when `strings.ToLower("${1}${2}")` is one of GitLab's default closing
     words (the comparison is case-insensitive; the original case is kept in the output):
     `close`, `closes`, `closed`, `closing`, `fix`, `fixes`, `fixed`, `fixing`, `resolve`, `resolves`, `resolved`,
     `resolving`, `implement`, `implements`, `implemented`, `implementing`. Words such as `fixture` stay unchanged
     because of `\b`.

`glSafe` applies rules 1, 2 and 3, then clips. `glSafeCommit` applies rule 3 only, then clips to 500 bytes. A quick
action or a mention does nothing in a commit message, while a closing keyword closes the issue once the commit
reaches the default branch.

| Input | Output |
|---|---|
| `"/approve"` | `"​/approve"` |
| `"  /merge now"` | `"  ​/merge now"` |
| `"a /approve b"` | unchanged (the `/` is not at the start of the line) |
| `"a /close b"` | `"a /clos​e b"` (rule 3 still breaks the keyword) |
| `"ping @alice"` | `"ping @​alice"` |
| `"Closes #12"` | `"Clos​es #12"` |
| `"CLOSES #12"` | `"CLOS​ES #12"` |
| `"closes #1, #2 and grp/p#3"` | `"clos​es #1, #2 and grp/p#3"` |
| `"Fixes issue #4"` | `"Fix​es issue #4"` |
| `"Resolves https://h/g/p/-/work_items/9"` | `"Resolv​es https://h/g/p/-/work_items/9"` |
| `"Fixes ABC-1"` | `"Fix​es ABC-1"` |
| `"fix the fixture"` | `"fix​ the fixture"` |
| `"#12 alone"` | unchanged (§9) |

§8 step 4 is the live check that GitLab acts on none of these outputs. As a second layer, §8 step 3 turns off
auto-close on the default branch.

## 5. Errors and placement

### 5.1 One table and one carrier type

```go
// githosts.go — exported so internal/api can test them with errors.Is
var (
    ErrNoWriteToken       = errors.New("automation merge requests on this host need its write token")
    ErrWriteTokenRejected = errors.New("the git host refused the write token for this repository")
    ErrGitHostRedirected  = errors.New("the git host redirected the API")
    ErrGitHostUnreachable = errors.New("the git host could not be reached")
    ErrBranchExists       = errors.New("the branch already exists on the git host")
    ErrMROpenConflict     = errors.New("an open merge request from this branch is not the tool's")
    ErrMRRefused          = errors.New("the git host refused the merge request")
)
// ErrNoOrigin and ErrOriginUnsafe are declared in worktree.go (§3.2).

type HostError struct {
    Kind   error  // one of the sentinels above (or ErrNotGitHub)
    Host   string // the git host
    Branch string // qa-auto/<code>, when known
    Status int    // the HTTP status for ErrMRRefused, else 0
}
func (e *HostError) Unwrap() error { return e.Kind }
func (e *HostError) Error() string // the "API / job message" column below, with <host>, <SLUG>, qa-auto/<code> and <status> filled in
```

Every error the GitLab path returns from `Push`, `OpenPR`, `Commit` and the gate is a `*HostError`, so
`errors.Is(err, ErrWriteTokenRejected)` works and `err.Error()` is already the user-facing message.
`Machine.publish` keeps its prefixes (`"commit failed: %v"`, `"push failed: %v"`, `"opening the pull request failed:
%v"`, `machine.go:720,723,740`); the job's `fail` line therefore reads, for example, `push failed: qa-auto/TC-1 already
exists on <host>. Delete that branch …`. No layer translates messages.

| Kind | `Error()` of a `HostError` (= API / job message) | Where | HTTP | JSON `code` |
|---|---|---|---|---|
| `ErrNotGitHub` (existing) | `errPRNeedsGitHub` (unchanged) | gate, Push, OpenPR | 409 | `not_github` |
| `ErrNoWriteToken` | "Automation merge requests on <host> need the write token QA_GIT_WRITE_TOKEN__<SLUG> (a GitLab Developer token with api and write_repository). If <host> is not a GitLab server, this tool cannot open merge requests there." | gate, Push | 409 | `no_write_token` |
| `ErrWriteTokenRejected` | "The write token for <host> cannot open merge requests on this repository (expired, revoked, missing scope, wrong project, role below Developer, merge requests or repository disabled, project archived, or qa-auto/* protected)." | gate, Push, OpenPR | 409 | `write_token_rejected` |
| `ErrGitHostRedirected` | "<host> redirected its API; a relative URL root or a proxy in front of GitLab is not supported." | gate, OpenPR | 502 | `git_host_redirected` |
| `ErrGitHostUnreachable` | "<host> could not be reached; try again later." In a job, followed by " The branch qa-auto/<code> may be left in place." when a branch is known, and after a failed POST by " A merge request may have been created; check qa-auto/<code> on <host> before running the action again." | gate, OpenPR | 502 | `git_host_unreachable` |
| `ErrBranchExists` | "qa-auto/<code> already exists on <host>. Delete that branch (and close its merge request, if any), then run the action again." | Push (job) | — | — |
| `ErrMROpenConflict` | "An open merge request from qa-auto/<code> on <host> does not match this push; the branch is left in place. Close that merge request and delete the branch, then run the action again." | OpenPR (job) | — | — |
| `ErrMRRefused` | "<host> refused the merge request (<status>); the branch qa-auto/<code> is left in place." | OpenPR (job) | — | — |
| `ErrOriginUnsafe` | "The automation repo's git config is not safe for a write-token push (a key outside the allow-list, a second origin or url, or an origin that does not match the product repo). Fix the clone's .git/config or re-clone it." | Push, OpenPR, Commit (job) | — | — |
| `ErrNoOrigin` | "The automation worktree has no origin remote." | Push, OpenPR, Commit (job) | — | — |
| any other error from the gate | "internal error" | API | 500 | `internal` |

**API mapping.** One function in `api/case_automation.go`:

```go
func gateErr(err error, repoURL string) *caseErr // errors.Is in table order; Msg = err.Error() for a *HostError, else the table text with <host> from repoURL; default 500 internal
```

### 5.2 Placement

- **`enqueueCaseAction`** (`case_automation.go:272`). The gate replaces the `not_github` row of the switch: it comes
  after `no_repo`, for `action != "run"`, as `r.gate(ctx, repoURL, false)`.
- **`epic_batches.go:410-413`.** The gate replaces the `IsGitHub` block, after `no_repo`.
- **Coded HTTP answers.** `handleCaseAction` (`case_automation.go:181-189`) and `gaosAutomation`
  (`gaos_automation.go:219-231`) now answer refusals with `writeCodedError(w, e.Status, e.Code, e.Msg)`, so GAOS
  gets the code. The `ActiveJobID` branch keeps its JSON shape and adds `"code"`.
- **Epic driver** (`epic_batches.go:599-606`):
  - `git_host_unreachable` and `git_host_redirected` join the "nothing more this tick" branch: the batch stays
    `running` and the next tick tries again.
  - `no_write_token` and `write_token_rejected` need a person (a new token and a redeploy). They end the batch with
    the existing terminal status: `setBatchStatus(ctx, d, id, epicauto.BatchStopped, msg)` (`epic_batches.go:226`,
    `epicauto.go:24`), with the §5.1 message as the note. After fixing the token, the operator starts the epic batch
    again; cases that already have a spec are skipped by the existing eligibility rule.
  - The note for the retried codes is written with a new helper that only touches running rows and only when the note
    changes:

    ```go
    func setBatchNote(ctx context.Context, d *db.DB, id int64, note string) error
    // UPDATE epic_batches SET note = ? WHERE id = ? AND status = 'running' AND note <> ?
    ```

  - The first successful enqueue after a gate error calls `setBatchNote(ctx, d, id, "")`, which clears it.

### 5.3 The gate at approval and before publish

- **At approval.** The two places that record an *approve* decision call `r.gate(ctx, repoURL, true)` (uncached) for
  a job on a non-GitHub repo **before** recording it: the dashboard door `handleJobApproval`
  (`POST /api/jobs/{id}/approval`, `job_events.go:228`) and the GAOS door `applyGaosAnswer` (`approval_relay.go:105`,
  reached from `gaos_inbox_inbound.go:80` and the relay at `approval_relay.go:185,201`). Reject and changes decisions
  are not gated.
  If it fails, the dashboard request answers the §5.1 status and code; the GAOS door returns the error to its caller,
  which keeps the Inbox item open. In both cases the approval is **not** recorded and the job keeps waiting. An operator can fix the token and approve again; no AI generation, staging run or review is lost.
- **Before publish.** `poolRepo.Commit` (`case_automation.go:914`) first calls `r.gate(ctx, p.repo.RepoURL, true)`,
  uncached. If that fails, the job fails at `StepPush` with the §5.1 message, before anything is committed or pushed.
  `Machine.publish` (`machine.go:700-741`) calls Commit, then Push, then OpenPR, so a token that expired or was
  revoked in the seconds between approval and publish is caught before any remote change.

## 6. Tests

Commands, run from `ai-backend/`:

```
gofmt -l internal/services/repopool internal/api     # prints nothing
go vet -mod=mod ./internal/services/repopool/... ./internal/api/...
go test -mod=mod ./internal/services/repopool/ -run 'GitLab|WriteToken|WriteEnv|PRWriteReady|Gate|Origin|Config|GlSafe|RunWrite|Push|OpenPRRefusesNonGitHubOrigin'
go test -mod=mod ./internal/api/ -run 'CaseCreateOnNonGitHub|CaseGate|ApprovalGate|EpicBatchGitLab|EpicDriver|SpecAutoMergeGitLab|GaosAutomationGate'
go test -mod=mod ./...
```

**New tests in `repopool/gitlab_test.go`** (all use `httptest`; none touch the network):

- `TestGlSafeGolden`: the §4.5 table.
- `TestGlSafeCommitOnlyKeywords`.
- `TestGlSafeClip`: validate, then neutralise, then clip at 255 bytes on a rune boundary.
- `TestGitLabClientRefusesRedirect`: production `httpClient` against a 302.
- `TestGitLabClientRefusesUnknownHostAndHTTP`.
- `TestGitLabClientCapsBody`.
- `TestGitLabClientKeepsEscapedPath`: the server sees `%2F`.
- `TestGitLabOpenPRCreates`: body fields, the numeric id from `repoURL`'s probe in the path, the URL per G5.
- `TestGitLabOpenPROutcomeTable`: one case per row of the §4.2 outcome table (the lookup schedule is a package
  variable `mrLookupSchedule` that tests shorten), including 409 with a matching MR,
  409 with a foreign-author MR, a POST timeout where the MR appears on a later lookup attempt, a POST timeout with
  zero results (`ErrGitHostUnreachable` naming the branch), and a lookup that itself returns 502.
- `TestGitLabOpenPRRefusesForkOrOtherBranchHead`.
- `TestGitLabOpenPRStatusMessages`: 3xx, 401, 403, 404, 422, 429, 500 and timeout map as §4.3; every error is a
  `*HostError` whose `Error()` is the §5.1 message.

**New tests in `repopool/githosts_test.go`:**

- `TestWriteTokenEnvName`.
- `TestTokenValuesIncludesWriteTokens`.
- `TestPRWriteReady`, covering:
  - GitHub;
  - unknown host;
  - no token;
  - token self not active, and missing scope;
  - effective level 20;
  - member inactive;
  - MR feature disabled;
  - 429;
  - 3xx;
  - project archived; repository disabled;
  - `autoclose_referenced_issues: true` logs the warning and still passes;
  - ok-then-cached for 5 minutes (via `now`), with project and user id;
  - failure cached for 30 seconds;
  - a caller context cancelled during the probe: error returned, nothing cached;
  - `PRWriteReadyFresh` bypassing the cache.
  Each case starts with `resetGateCache(t)`.

**New tests in `repopool/worktree_test.go`:**

- `TestReadWorktreeConfigGrammar`: sections and subsections, quoted subsections with escapes, `#`/`;` and inline
  comments, case-folded keys, a bare key, quoted values with escapes, and the refusals (a continuation line, a key
  outside a section, a malformed header).
- `TestOriginURLFromWorktreeFiles`, covering:
  - a `.git` directory;
  - a `.git` file with a relative `gitdir`;
  - absolute and relative `commondir`;
  - missing origin (`ErrNoOrigin`);
  - two `url` keys, and two `[remote "origin"]` sections (`ErrOriginUnsafe`).
- `TestOriginKindTable`: one case per row of §3.2, run after the existing validations.
- `TestRunWriteAllowList`: refused (`ErrOriginUnsafe`, no git run) for `http.sslVerify=false`, `http.proxy`,
  `http.<url>.sslCAInfo`, `http.curloptResolve`, `url.*.insteadOf`, `url.*.pushInsteadOf`, `http.*.extraHeader`,
  `credential.*`, `core.fsmonitor`, `core.hooksPath`, `remote.origin.pushurl` other than `DISABLED`, `[include`, and
  any of these in `config.worktree`; accepted for a plain clone and for `pushurl = DISABLED`.
- `TestPushRepoTargetIsRepoURL`: the push argv names `fetchURL(repoURL)`; an origin whose host or path differs from
  `repoURL` (case-insensitively) gives `ErrOriginUnsafe`; an empty `repoURL` on a GitLab origin gives
  `ErrOriginUnsafe`.
- `TestPushGitLabNoWriteTokenRunsNoGit`.
- `TestWriteEnvGitSeesOnlyWriteHelper`: builds the private git directory, runs a real `git config --get-all
  credential.https://example.com.helper` with `writeEnv("example.com", dir)` and expects exactly one non-empty value
  that names the write variable; checks `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`, `LC_ALL=C`, no
  `GH_TOKEN` and no read-token variable, and that the token is not in argv or in the config file.
- `TestRunWritePrivateGitDir`: plants `http.https://example.com/.sslVerify=false`, `url.<x>.insteadOf` and a bogus
  `remote.origin.url` in the clone's config **after** the allow-list check, then calls `runWrite` against a local bare
  remote: the push succeeds to the given URL, the temp directory is gone afterwards, and none of the planted values
  were read (the temp config is the only config, checked with `GIT_TRACE`-free assertions on the result).
- `TestPushRepoRefusesUnparseableRepoURL`: a `repoURL` that `parseHostURL` rejects gives `ErrOriginUnsafe` and no git
  run (never a GitHub URL from `fetchURL`).
- `TestCommitGitLabIdempotent`: a second Commit with the same file and message on a GitLab origin returns `nil` without
  a new commit.
- `TestGitLabOpenPRAdoptUpdatesText`: an adopted MR gets a `PUT` with the neutralised title and description.
- `TestRunWriteIgnoresPrePushHook`: plants a failing `pre-push` hook in the repo's `.git/hooks`, then calls
  `runWrite(ctx, dir, "example.com", <path of a local bare repo>, sha, branch)` directly. It expects success with the
  hook not run.
- `TestPushRejectionMapping`: one case per row of the §3.3 table, in its order of precedence, from recorded git
  output.
- `TestCommitGitLabAppliesGlSafeCommit`: a GitLab origin is neutralised; a GitHub origin is unchanged.
- `TestPushOpenPRGitHubUnchanged`: the GitHub origin still goes through `run` and `gh`, through both the old and the
  `…Repo` methods.

**New tests in `api/`:**

- `TestCaseGateCodes` (`case_automation_test.go`): with a fake `prWriteReady`, every §5.1 API row gives its HTTP
  status and code through `handleCaseAction`. Accepted when the gate is ok.
- `TestGaosAutomationGateCode` (`gaos_automation_test.go`): the GAOS route answers 409 `no_write_token` with a
  `code`.
- `TestEpicBatchGitLabGate` (`epic_batches_test.go`): 409 `no_write_token` without a token; accepted with an ok
  fake gate.
- `TestEpicDriverGateErrors` (`epic_batches_test.go`): `git_host_unreachable` stops the tick, keeps the batch
  running and sets the note once (a second tick with the same error writes nothing); the next successful enqueue
  clears the note; `write_token_rejected` and `no_write_token` end the batch as `stopped` with the message.
- `TestApprovalGate` (`job_events_test.go`, new, and `approval_relay_test.go`): an *approve* on a GitLab job with a failing fake
  gate answers the §5.1 code, records nothing and leaves the job waiting, on both the dashboard and the GAOS door;
  reject and changes are not gated; with an ok gate the approval is recorded.
- `TestSpecAutoMergeGitLabRefusedFirst` (`spec_auto_merge_test.go`): `refused:gitlab-no-branch-guard`, with no GAOS
  call and no git call. Also, `refused:disabled` still wins when the switch is off.

**Modified existing tests:**

- `api/monorepo_test.go:173-187` is the tail of `TestCaseRunUsesSubDirAndRefusesMOB`. It is extracted into a new
  test, `TestCaseCreateOnNonGitHubNeedsWriteToken`, with its own `caseFixture` and `withGitHosts(t,
  "git.example.com")`, the same skip guard, and `t.Setenv("QA_GIT_WRITE_TOKEN__GIT_EXAMPLE_COM", "")`. It expects 409
  with `code` `no_write_token` and the §5.1 message, both in the job layer and over HTTP.
- `repopool/githosts_test.go:297-319` (`TestOpenPRRefusesNonGitHubOrigin`) adds `withGitHosts(t, "git.example.com")`:
  - an allowed-host https origin without a write token now gives `ErrNoWriteToken`;
  - a host that is not allowed, or an ssh/scp form, still gives `ErrNotGitHub`;
  - the `remoteOffGitHub` table (311-318) is unchanged.

## 7. Target Files

**`ai-backend/internal/services/repopool/`:**

- Create `gitlab.go`: `glClient`, the calls, the gate probe, the `OpenPR` GitLab path, `glSafe`, `glSafeCommit`,
  `clip`.
- Create `gitlab_test.go`.
- Modify `githosts.go`: `WriteTokenEnvName`, the exported errors, `HostError`, `TokenValues`, `PRWriteReady`,
  `PRWriteReadyFresh`, `gitlabProjectID`, `gateCache`, `now`.
- Modify `githosts_test.go`.
- Modify `repopool.go`: `runEnv`, `credentialHelper(host, varName)`, `writeEnv`, `runWrite` (private git directory).
- Modify `worktree.go`: the config reader, `originURL`, `originKind`, the allow-list, `PushRepo`, `OpenPRRepo`, the
  `Push`/`OpenPR` wrappers and the `Commit` dispatch.
- Modify `worktree_test.go`.
- Modify `probe.go`: the `credentialHelper` call site gets the read variable name.
- Modify `README.md`.

**`ai-backend/internal/api/`:**

- Modify `router.go`: the `prWriteReady` field and `gate` helper.
- Modify `case_automation.go`: the gate row, `gateErr`, `handleCaseAction` using `writeCodedError`, `poolRepo.Commit`
  re-check, `poolRepo.Push`/`OpenPR` calling `PushRepo`/`OpenPRRepo`, the codes in the `caseErr.Code` comment at
  `:216`.
- Modify `job_events.go` (`handleJobApproval`) and `approval_relay.go` (`applyGaosAnswer`): the gate on approve.
- Modify `gaos_automation.go`: `writeCodedError` on refusals.
- Modify `epic_batches.go`: the gate, the driver switch and `setBatchNote`.
- Modify `spec_auto_merge.go`: check 1a.
- Modify `case_automation_test.go`, `gaos_automation_test.go`, `epic_batches_test.go`, `spec_auto_merge_test.go`,
  `monorepo_test.go`, `approval_relay_test.go`.
- Create `job_events_test.go` (the dashboard-door half of `TestApprovalGate`).
- Modify `README.md`: the `not_github` row and the new codes.

**Other ai-backend files:**

- Modify `ai-backend/cmd/server/main.go`: the startup log line.
- Modify `ai-backend/internal/config/README.md`: the env list.
- Modify `ai-backend/.env.example`.

**Deploy:**

- Modify `deploy/qa-tool/.env.prod.example`.
- Modify `deploy/qa-tool/README.md`.

**`docs/designs/`:**

- Create `GITLAB_MERGE_REQUESTS.md` (this file).
- Modify `SITEMAP.md`.
- Modify `MONOREPO_AND_GIT_HOSTS.md`: D5 and §6 point here.
- Modify `GAOS_RELEASE_B.md`: the §4 table, check 1a.
- Modify `CONFIGURATION_AND_SECRETS.md`: the write token, deploy env only.

No schema change, no dashboard change, no config-store change, no `services/knowledge` change.

## 8. Operator setup and verification

1. **Create a write token.** On the GitLab project used as the automation repo, create a **project** access token:
   - role **Developer**;
   - scopes **`api`** and **`write_repository`**;
   - with an expiry.

   It serves this one automation repo. A second automation repo on the same host needs a **group** access token over
   both projects instead, which gives the token that whole group (R1).
2. **Install it.** Put the token in the instance env file as `QA_GIT_WRITE_TOKEN__<SLUG>` and redeploy that instance.
   The redeploy is a separate approval.
3. **GitLab project settings:**
   - Keep the default branch protected for Maintainers, for both push and merge. The token cannot merge, and nothing
     here merges.
   - Leave `qa-auto/*` unprotected, so the token can push.
   - Keep secret CI/CD variables Protected.
   - Protect tags.
   - Turn off **Settings → Repository → "Auto-close referenced issues on default branch"**. The gate logs a warning
     while it is on.
   - Make sure jobs on unprotected branches run only on isolated runners.
4. **Live check.**
   - `create-automation` on one case gives an MR from `qa-auto/<case>`, with the URL the tool built.
   - An MR whose title or description contains `/approve`, `@all`, `Closes #1`, `Closes issue #1` and `Fixes ABC-1`
     (put there through the case title) runs nothing, notifies nobody and links nothing.
   - Without the token, the action answers 409 `no_write_token`.
   - The startup and gate logs show no `auto-closes referenced issues` warning for the project.
   - Approving a job after the token is revoked answers `write_token_rejected` and leaves the job waiting.

## 9. Non-goals and what keeps refusing

- **GitLab paths not added:** learning-loop PRs (`learning_loop.go:515`), knowledge publish
  (`knowledge_publish.go:138`) and catalog edit (`knowledge_catalog_edit.go:114`). They keep their `IsGitHub` gates
  and messages.
- **GitHub-only operations:** `PRStatus`, `LabelPR` (`prstatus.go:66-80`), `MergePR`, `EnableAutoMerge`,
  `DisableAutoMerge` and `PRRepo` (`automerge.go`). No GitLab MR URL reaches them in scope.
- **GAOS case proposals** accept only GitHub PR URLs (`gaos_case_proposals.go:38,92`). They are unchanged.
- **Auto-merge on GitLab** (G6), and any emulation of a branch guard.
- **Neutralising bare references** (`#n`, `!n`, `~label`). They only add cross-reference system notes.
- **Not supported:**
  - other forges, such as Gitea or Bitbucket, on an allowed host. The probe refuses them, and the `no_write_token`
    message says so.
  - GitLab under a relative URL root, or behind a proxy that redirects the API (`git_host_redirected`).
  - ssh or scp origins on an allowed host (`refused`).
  - the write token in the config store (G8).
- **Unchanged:** GitHub behaviour and the read-token flows.

## 10. Risks (GitLab CE 19.x)

- **R1. Write token rights.** The write token (Developer + `api`) can push to any unprotected branch, approve MRs,
  start pipelines on unprotected refs, play manual jobs and create unprotected tags. A group token can do this in
  every project of its group.
  - The code pushes only `qa-auto/*`, to `repo_url` given explicitly, from a private git directory whose config the
    tool writes (TLS on, no proxy or redirects, no hooks, no global or system config), so the clone's config is never
    read by the push; a clone config outside the allow-list is refused as well (G10, §3.2, §3.3).
  - It calls only the endpoints in §4.2.
  - `glSafe` keeps generated text from acting.
  - §8 step 3 bounds the rest: protected default branch, protected variables, protected tags and isolated runners.
- **R2. Manual merges.** Every spec MR on GitLab needs a person to merge it (G6). Accepted.
- **R3. Token expiry or revocation.** The token can expire or be revoked between enqueue and approval. The approval
  itself is gated uncached (§5.3), so it is refused and the job keeps waiting with no work lost. Publish re-checks it
  again before committing, which covers the seconds between approval and publish. Within one publish (a few seconds), a revocation between push and POST leaves the branch. The job message
  names it and the recovery step.
- **R4. Push rejected.** On CE, a push of `qa-auto/<code>` can be rejected for three reasons:
  - The branch already exists, from an earlier MR. This gives `ErrBranchExists` with a recovery step.
  - Someone protected `qa-auto/*`. GitLab answers `[remote rejected] … You are not allowed to push code to protected
    branches`, which §3.3 row 1 maps to `write_token_rejected`.
  - A file is over the size limit (`[remote rejected] … pre-receive hook declined` without `protected branch`). Git's
    sanitised error passes through (§3.3 row 4).

  Push rules, such as checking the commit email, are an EE feature and are not considered.
- **R5. Half-done publish.** If the push succeeds and the MR cannot be created or adopted (422, a conflict, or
  unreachable after 70 seconds of lookups, §4.2), the branch stays on the remote. Publish is idempotent (§3.4): a
  retried publish of the same job skips the commit, pushes the same SHA as a no-op, and adopts an MR an earlier attempt
  opened. The job fails with a message that names
  `qa-auto/<code>` and the recovery step. A later attempt then hits `ErrBranchExists` until the branch is deleted.
  The branch is not deleted automatically, because that would need a second write call while the host may be failing.

## 11. Changes since rev 1

- **Scope cut** to Push and OpenPR, for the case and epic flows only (G1).
- **Removed:** `PRForge`, `forge.go`, the GitLab `PRStatus`, `LabelPR` and `MergePR`, the GET-first lookup, and the
  no-token status-read logging.
- **Added:** the gate with a token probe, the URL built by the tool, check 1a, an exact `glSafe`, the `runWrite`
  environment, the test hook, the error table, and test names and commands.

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

## 13. Changes since rev 2

- **`runWrite`:**
  - the environment is built in one pass by `childEnvFor`, so the indexes stay contiguous;
  - hooks are off on push;
  - pushes are refused when the local config redirects them;
  - there is a non-fast-forward message;
  - `runEnv` is factored out, and `credentialHelper` now takes the variable name.
- **Origin handling:** `originKind` is one fail-closed dispatch table, with a specified config parser.
- **The gate:**
  - It checks token self (active, scopes), the effective member level, and whether merge requests are enabled.
  - Successes are cached for 5 minutes and failures for 30 seconds, with a `now` seam and its own 10-second timeout.
  - It runs again uncached before publish.
  - `Router.prWriteReady` is the test seam.
- **`OpenPR`:**
  - It posts to the numeric project id.
  - On 409, timeout or 5xx it adopts an existing MR only when the branch head equals `HeadSHA`.
  - When it fails, the message names the leftover branch.
- **Errors and placement:**
  - one error table with exact texts;
  - `writeCodedError` in `handleCaseAction` and the GAOS route;
  - the epic driver stops the tick on gate errors.
- **`glSafe`:** it now breaks the closing keyword itself, and clips after neutralising.
- **TLS and the test hook:** the production client keeps its own policy; tests inject only the dial target and the
  CA.
- **Check 1a** uses `!IsGitHub(prURL)`, placed between `a.on()` and the GAOS call.
- **Documentation:**
  - token-per-host and group-token trade-off stated;
  - risks R3–R5 rewritten for CE;
  - Target Files marked Create or Modify;
  - JSON structs and the `RawPath` rule;
  - the startup log format;
  - the extracted `monorepo_test`.

## 14. Assumptions checked only live (§8 step 4)

- GitLab does not act on a line whose first non-blank character is U+200B followed by `/`.
- GitLab does not act on `@` followed by U+200B, or on a closing keyword broken by U+200B.
- `GET /projects/:id/members/all/:user_id` returns the token user's effective level for project and group access
  tokens on CE 19.x.
- Rule 3 of §4.5 uses GitLab's **default** closing pattern. A self-managed instance can change it
  (`gitlab_rails['gitlab_issue_closing_pattern']`); then the word list protects nothing, and the only safeguard left is
  the auto-close setting of §8 step 3, which the gate checks and warns about (§4.2 call 3).
- GitLab's push rejection texts used in §3.3 (`[remote rejected]`, `protected branch`, `HTTP Basic: Access denied`)
  are those of CE 19.x with `LC_ALL=C`.

If any of these fails, §4.5 or §4.2 changes before the implementation PR merges.

## 15. Round 2 triage

Prefixes: **rd** = readiness, **des** = design, **cb** = codebase-details, each followed by the finding's number in
its report. Severities are as the reviewers reported them.

| Finding | Sev | Disposition | Note |
|---|---|---|---|
| rd-1 `runWrite` index gap | Blocker | PROPOSE FIX | §3.3 `childEnvFor`, contiguous; `TestRunWriteEnvGitSeesOnlyWriteHelper` runs git |
| rd-2 origin dispatch incomplete | Major | PROPOSE FIX | §3.2 `originKind` table, fail closed |
| rd-3 `originURL` underspecified | Major | PROPOSE FIX | §3.2 algorithm, `readRegular`, `ErrNoOrigin`, cases in §6 |
| rd-4 gate state and seams | Major | PROPOSE FIX | §4.4 `gateCache`, key, `now`, `Router.prWriteReady` |
| rd-5 test hook bypasses client; TLS name | Major | PROPOSE FIX | §4.1 inject `dial` and `rootCAs` only; test host `example.com` |
| rd-6 job error contract | Major | PROPOSE FIX | §5.1 one table; push auth and non-fast-forward mapped |
| rd-7 409 races async MR sha | Major | PROPOSE FIX | §4.2 compare branch head with `HeadSHA` |
| rd-8 `group_access` on subgroups | Major | PROPOSE FIX | §4.2 effective level via `members/all/:user_id`; §14 |
| rd-9 missing tests; regex | Major | PROPOSE FIX | §6 tests added; `-run` covers `RunWrite`, `Push`, `Origin` |
| rd-10 closing-keyword lists, work items | Major | PROPOSE FIX | §4.5 breaks the keyword itself |
| rd-11 `glSafe` vs length checks | Nit | PROPOSE FIX | §4.5 validate, neutralise, clip |
| rd-12 `monorepo_test` extract | Nit | PROPOSE FIX | §6 extracted with `Setenv` |
| rd-13 check 1a predicate | Nit | PROPOSE FIX | G6 `!IsGitHub(prURL)` at `:56-59` |
| rd-14 startup log format | Nit | PROPOSE FIX | §3.1 exact `log.Printf` |
| rd-15 JSON structs, URL, odd statuses | Nit | PROPOSE FIX | §4.1 structs, `RawPath`; §4.3 |
| rd-16 gate latency | Nit | PROPOSE FIX | §4.4 10 s context; failures cached 30 s |
| des-1 token exposed to `pre-push` hooks, push redirects | Major | PROPOSE FIX | §3.3 hooks off, `--no-verify`, unsafe config refused; tests |
| des-2 index gap | Major | PROPOSE FIX | as rd-1 |
| des-3 gate only at enqueue; R3/R5 | Major | PROPOSE FIX | §5.3 uncached re-check before Commit; R3 and R5 rewritten |
| des-4 scopes and MR feature not checked | Major | PROPOSE FIX | §4.2 calls 1 and 3 |
| des-5 409 async race; non-fast-forward | Major | PROPOSE FIX | §4.2 branch head; §3.3 `ErrBranchExists` |
| des-6 POST timeout leaves an unrecorded MR | Major | PROPOSE FIX | §4.2 adoption lookup on a timeout or 5xx too |
| des-7 epic driver re-probes | Major | PROPOSE FIX | §5.2 stop the tick plus a note; failures cached |
| des-8 one token per host | Major | PROPOSE FIX | G3 stated plainly; §8 step 1; R1 |
| des-9 closing-keyword forms | Major | PROPOSE FIX | §4.5 keyword broken; §8 auto-close off |
| des-10 test hook skips the redirect test | Major | PROPOSE FIX | §4.1 production client in tests |
| des-11 429/3xx as rejected | Nit | PROPOSE FIX | §4.3 |
| des-12 origin failure, non-allowed host | Nit | PROPOSE FIX | §3.2 |
| des-13 check 1a predicate; GAOS token | Nit | PROPOSE FIX | G6; §1 says GAOS shows unknown `refused:*` tokens |
| des-14 R4 cites EE push rules | Nit | PROPOSE FIX | R4 rewritten for CE |
| des-15 non-GitLab allowed host | Nit | PROPOSE FIX | §5.1 `no_write_token` message; §9 |
| des-16 `%2F` behind proxies | Nit | PROPOSE FIX | numeric id after the probe; path only in the probe |
| des-17 TLS source, gate latency | Nit | PROPOSE FIX | G10; §4.4 |
| cb-1 `no_write_token` code not reaching callers | Major | PROPOSE FIX | §5.2 `writeCodedError` in `handleCaseAction` and `gaosAutomation`; tests |
| cb-2 gate only at enqueue | Major | PROPOSE FIX | as des-3 |
| cb-3 index gap | Major | PROPOSE FIX | as rd-1 |
| cb-4 epic driver | Major | PROPOSE FIX | as des-7 |
| cb-5 gate seam for API tests | Major | PROPOSE FIX | `Router.prWriteReady` |
| cb-6 closing-keyword forms | Major | PROPOSE FIX | as des-9 |
| cb-7 §7 without Create/Modify | Major | PROPOSE FIX | §7 marked |
| cb-8 `monorepo_test` tail | Nit | PROPOSE FIX | as rd-12 |
| cb-9 `githosts_test` range | Nit | PROPOSE FIX | 297-319 |
| cb-10 `registry.go` path | Nit | PROPOSE FIX | G8 full path |
| cb-11 reuse `HeadSHA` | Nit | PROPOSE FIX | §4.2 |
| cb-12 `runEnv`, helper takes variable | Nit | PROPOSE FIX | §3.3 |
| cb-13 MONOREPO §3 wording | Nit | PROPOSE FIX | §1 reworded |
| cb-14 1a reorders `bad-pr-url` | Nit | PROPOSE FIX | G6 says so |
| cb-15 origin cases, `pushurl` | Nit | PROPOSE FIX | §3.2 |
| cb-16 `RawPath` | Nit | PROPOSE FIX | §4.1 |
| cb-17 429 mapping; gate scope | Nit | PROPOSE FIX | §4.3; G4 lists both call points |
| cb-18 neutralised text vs limits | Nit | PROPOSE FIX | §4.5 order and clip |

No finding is contested.

## 16. Round 3 triage

Prefixes: **rd** readiness, **des** design (`GITLAB_MERGE_REQUESTS-review-3-*.md`). Severities are as reported.

| Finding | Sev | Disposition | Note |
|---|---|---|---|
| des-1 local git config can turn off TLS or reroute the push | Blocker | PROPOSE FIX | G10; `writeEnv` ignores global/system config; `-c http.sslVerify=true -c http.proxy= -c http.followRedirects=false`; allow-list over the shared config and `config.worktree` (§3.2); `TestRunWriteAllowList` |
| des-2 push target comes from the worktree | Major | PROPOSE FIX | G2: push to `fetchURL(repo_url)`, MR on the gate's project id; origin only a consistency guard; one origin, one `url`, no `insteadOf` |
| des-3 lookup after timeout disagrees with the table | Major | PROPOSE FIX | §4.2 outcome table; 3 attempts over about 10 s; zero → `ErrGitHostUnreachable` naming the branch |
| des-4 adoption ignores the author | Major | PROPOSE FIX | `author.id` must equal the token user's id, cached with the project id |
| des-5 publish re-check throws away approved work | Major | PROPOSE FIX | §5.3 gate at approval on both doors; Commit re-check stays |
| des-6 sentinels cannot carry the message | Nit | PROPOSE FIX | `HostError` (§5.1); `Error()` is the message; prefixes kept |
| des-7 push-rejection mapping; locale | Nit | PROPOSE FIX | §3.3 table with precedence; `LC_ALL=C`; R4 fixed |
| des-8 caller cancel cached | Nit | PROPOSE FIX | §4.4 `context.WithoutCancel`; caller-context errors not cached |
| des-9 `pushurl=DISABLED` marker breaks Commit | Nit | PROPOSE FIX | §3.2: recognised as the tool's marker; GitHub path reads no extra config |
| des-10 epic retries person-only errors forever | Nit | PROPOSE FIX | §5.2: `no_write_token`/`write_token_rejected` end the batch as `stopped` |
| des-11 archived / repository disabled / protected `qa-auto/*` | Nit | PROPOSE FIX | §4.2 call 3; protected branch mapped at push (§3.3 row 1) |
| des-12 custom closing pattern | Nit | PROPOSE FIX | §14; gate warns on `autoclose_referenced_issues` |
| rd-1 job/API message cannot be produced | Major | PROPOSE FIX | `HostError`, exported sentinels, `gateErr(err, repoURL)` |
| rd-2 golden row contradicts rule 3 | Major | PROPOSE FIX | `"a /approve b"` unchanged; `"a /close b"` row shows the break; case-insensitive comparison stated |
| rd-3 adoption-lookup failure cases | Major | PROPOSE FIX | §4.2 outcome table; OpenPR timeouts (30 s POST, 10 s lookups) |
| rd-4 push failure mapping vs R4 | Major | PROPOSE FIX | §3.3 table with exact substrings and precedence; R4 |
| rd-5 `runWrite` signature vs behaviour and tests | Major | PROPOSE FIX | `writeEnv(host, safeDirs...)`, `runWrite(ctx, dir, safeDirs, host, pushURL, branch)`, `childEnvFor` returns `(env, n)`; the allow-list check lives in `runWrite`; hook test calls `runWrite` directly |
| rd-6 redirect config incomplete; parser grammar | Major | PROPOSE FIX | allow-list replaces the block-list; `config.worktree` read; full grammar table; §3.2 row 4 requires `parseHostURL` |
| rd-7 batch note write | Major | PROPOSE FIX | `setBatchNote` SQL; written only on change; cleared on the next success |
| rd-8 OpenPR needs the project id | Nit | PROPOSE FIX | `gitlabProjectID(ctx, repoURL)`; `resetGateCache(t)` |
| rd-9 unnamed origin errors; check order | Nit | PROPOSE FIX | `ErrOriginUnsafe` named and in §5.1; `originKind` after the existing validations |

## 17. Changes since rev 3

- **Push target** is `product_repos.repo_url` (G2): new `PushRepo`/`OpenPRRepo` take it, the old `Push`/`OpenPR` stay
  as wrappers for the GitHub-only callers, and only `poolRepo` switches.
- **Git config hardening** (G10): global and system config ignored, TLS forced on, no proxy or redirects, `LC_ALL=C`,
  and an allow-list over the shared config and `config.worktree`; a full parser grammar.
- **Errors**: one `HostError` carrier with exported sentinels; `Error()` is the user-facing message.
- **OpenPR**: an outcome table for POST × lookup, three lookup attempts after a timeout or 5xx, adoption only of the
  token user's own MR, and stated timeouts.
- **Gate**: also at approval on both doors; probe under `context.WithoutCancel`; caller-cancel errors not cached;
  archived and repository-disabled projects refused; auto-close warning.
- **Push rejections**: an exact mapping table with precedence.
- **Epic driver**: `setBatchNote`; person-only errors end the batch as `stopped`.
- **Golden table** corrected; keyword comparison case-insensitive.

## 18. Round 4 triage

Prefix: **des** design (`GITLAB_MERGE_REQUESTS-review-4-design.md`). Severities are as reported.

| Finding | Sev | Disposition | Note |
|---|---|---|---|
| des-1 check-then-use on the clone config; URL-scoped keys beat `-c` | Blocker | PROPOSE FIX | §3.3: the push runs from a private, tool-owned `GIT_DIR` (temp, 0700, alternates to the clone's objects); git never reads the clone's config; G10 and R1 corrected; `TestRunWritePrivateGitDir` plants URL-scoped keys after the check |
| des-2 POST timeout loses the MR; retry redoes work | Major | PROPOSE FIX | §4.2 lookups until 70 s after the POST; §3.4 idempotent Commit; same-SHA push is a no-op; §5.1 message says an MR may exist |
| des-3 `fetchURL` GitHub fallback | Nit | PROPOSE FIX | §3.3: unparseable `repoURL` → `ErrOriginUnsafe` before `fetchURL`; test |
| des-4 adopted MR keeps old text | Nit | PROPOSE FIX | §4.2: adoption PUTs the current title and description |
| des-5 `core` block-list | Nit | PROPOSE FIX | §3.2: explicit `core` allow-list |

## 19. Changes since rev 4

- The write-token push uses a private temporary `GIT_DIR` with a tool-written config; `writeEnv` is a fresh minimal
  environment; `childEnvFor` is no longer needed.
- `core` keys are an explicit allow-list.
- Publish is idempotent on the GitLab path; the lookup after a failed POST runs until 70 s after it; an adopted MR's
  text is refreshed.
- An unparseable `repoURL` is refused before `fetchURL`.
