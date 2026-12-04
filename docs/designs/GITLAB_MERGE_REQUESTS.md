# GITLAB_MERGE_REQUESTS: spec merge requests on an allowed self-hosted GitLab host

Status: **In review (rev 3, 2026-12-04).**

- Rev 1 was reviewed by five EGM goldfish lenses. The reports are `GITLAB_MERGE_REQUESTS-review-1-*.md` in `.dev/docs/`
  and the triage is in §12.
- Rev 2 was reviewed by three lenses: design, readiness and codebase-details. The reports are
  `GITLAB_MERGE_REQUESTS-review-2-*.md` and the triage is in §15.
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
| G2 | **Dispatch.** One function, `originKind(wt)`, decides the path for Push, OpenPR and Commit (§3.2). It returns `github`, `local`, `gitlab` or `refused`, and it fails closed. Every allowed host is treated as GitLab; the gate probe (G4) confirms it is one. |
| G3 | **One write token per host.** The token is `QA_GIT_WRITE_TOKEN__<SLUG>`, using the same SLUG rule as `TokenEnvName`. It is a GitLab access token with role **Developer** (effective access level ≥ 30) and scopes **`api`** and **`write_repository`**. **A project access token serves exactly one automation repo on its host.** To serve two automation repos on the same host, use a group access token over their group, which is a wider blast radius (R1). The read token is unchanged and still serves clone, fetch, sync and run. |
| G4 | **One shared gate**, `repopool.PRWriteReady` (§4.4). Its checks: the host is allowed, the write token is set, the project is reachable, the token's effective level on the project is ≥ 30, the project's merge requests are enabled, and the token is active with scopes including `api` and `write_repository`. A success is cached for 5 minutes and a failure for 30 seconds. It is called (a) when the job is enqueued, by `case_automation.go` and `epic_batches.go`, and (b) uncached at the start of the job's publish step, before Commit (§5.3). |
| G5 | **Merge request shape.** Source branch `qa-auto/*` (`validAutoBranch`). Target branch is the `base` the caller passes, which is the repo's default branch, as today. The MR is not a draft and has `remove_source_branch: true`. Title and description go through `glSafe` (G7). The returned URL is **built by the tool** as `https://<host>/<path>/-/merge_requests/<iid>`, from the configured host, the origin's path and the response `iid`. GitLab's `web_url` is not used. |
| G6 | **Spec auto-merge on GitLab is refused.** GitLab CE cannot reserve `qa-auto/*` for the tool's identity, so the GitHub guarantee (GAOS_RELEASE_B.md §4 checks 8–9) cannot hold. A new check **1a** in that table answers **`refused:gitlab-no-branch-guard`** when `!repopool.IsGitHub(prURL)`. It sits between `a.on()` and the GAOS call (`spec_auto_merge.go:56-59`). This moves today's later refusal (check 6, `refused:bad-pr-url` from `PRRepo`, `spec_auto_merge.go:87-90`) earlier, before any GAOS call or git read. A refusal never fails the job; the MR stays open for a person to merge. `EnableAutoMerge`, `DisableAutoMerge`, `PRRepo` and `MergePR` are unchanged. |
| G7 | **Text neutralisation.** On a GitLab origin, `glSafe` (§4.5) is applied to the MR title and description, and `glSafeCommit` to the commit message. Each function validates the raw input first, then neutralises it, then clips it. |
| G8 | **Write token storage.** The token lives in the deploy env only (`.env.prod`), **not** in the config store. It is what lets this tool push to a customer's repository; keeping it out of the admin UI keeps it out of the database and out of what an admin session can change. Rotating it means editing the env and redeploying, which needs a separate approval (CLAUDE.md hard rule 8). The config store's key pattern (`ai-backend/internal/services/configstore/registry.go:57`, `^QA_GIT_TOKEN__…`) does not match this name, so the store ignores it. |
| G9 | **Write guard unchanged.** `repoWriteAllowed` (`product_repos.go:47-80`) still decides `RepoOpPush` and `RepoOpOpenPR` before every call. |
| G10 | **TLS trust.** The Go client and `git` both trust the system bundle, which an operator with a private CA extends with `SSL_CERT_FILE`. Neither can turn verification off. |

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

### 3.2 `originKind`: reading the origin without exec

```go
// worktree.go
type originKind int
const (originGitHub originKind = iota; originLocal; originGitLab; originRefused)
var errNoOrigin = errors.New("the worktree has no origin remote")
func originURL(wt string) (string, error)
func originKind(wt string) (kind originKind, host string, err error)
```

`originURL` reads files only. Every read goes through `readRegular` (`repopool.go:423`), which refuses symlinks and
caps the size at 1 MiB.

1. **Find the git directory.** `<wt>/.git` is either a directory or a file.
   - If it is a directory, it is the git directory.
   - If it is a file, its single line `gitdir: <p>` names the git directory. A relative `<p>` is resolved against
     `wt`.
2. **Find the common directory.** If `<gitdir>/commondir` exists, its single line names the common directory. A
   relative value is resolved against `<gitdir>`. If it does not exist, the common directory is `<gitdir>`.
3. **Parse `<commondir>/config`** with a minimal parser:
   - A section header is `[remote "origin"]` (ignoring whitespace and the case of `remote`).
   - Keys are matched without regard to case. A line is `key = value` with optional spaces; the value is trimmed,
     and a value in double quotes has its quotes removed.
   - The first `url` in the section wins.
   - If the file contains any `[include` or `[includeIf` section, or the origin section has a `pushurl` key, the
     function returns an error, which `originKind` maps to `refused`.
   - If the section or its `url` is missing, the function returns `errNoOrigin`.

`originKind` combines the URL with the host rules. The first matching row applies:

| Condition (in order) | Kind | Effect |
|---|---|---|
| `originURL` returned an error | — | Push, OpenPR and Commit return that error (fail closed; nothing falls through to `gh`) |
| `IsGitHub(url)` | `github` | today's code, unchanged |
| `!remoteOffGitHub(url)` (a local path) | `local` | today's code, unchanged |
| `https://` URL whose host passes `hostAllowed` | `gitlab` | GitLab path; `host` is set |
| anything else (an ssh/scp form on an allowed host, a host that is not allowed) | `refused` | `ErrNotGitHub`, no git run |

The `git remote get-url origin` exec in `OpenPR` (`worktree.go:305`) is replaced by `originKind`.

### 3.3 Push and `runWrite`

`Pool.Push(ctx, wt, branch)` keeps its signature. It branches on `originKind`:

- **`github` or `local`:** `run`, exactly as today.
- **`gitlab`:** `runWrite`. If the host's write variable is empty, it returns `ErrNoWriteToken` without running git.
- **`refused`:** `ErrNotGitHub`.

```go
// repopool.go
func runEnv(ctx context.Context, dir string, env []string, timeout time.Duration, name string, args ...string) (string, error)
func run(ctx context.Context, dir string, safeDirs []string, timeout time.Duration, name string, args ...string) (string, error) // = runEnv(ctx, dir, childEnv(safeDirs...), …)
func childEnvFor(skipHost string, safeDirs ...string) []string // childEnv, minus skipHost's read var and helper; indexes stay contiguous
func childEnv(safeDirs ...string) []string                     // = childEnvFor("", safeDirs...)
func credentialHelper(host, varName string) string              // the existing helper, naming varName (read: TokenEnvName(host))
func runWrite(ctx context.Context, dir string, safeDirs []string, host string, timeout time.Duration, args ...string) (string, error)
```

**`run` and `runEnv`.** `runEnv` holds today's `run` body (`repopool.go:384-415`): the process group kill, the
timeout and the output truncation. `run` becomes a one-line wrapper around it.

**How `runWrite` builds its environment** (one pass):

1. `env := childEnvFor(host, safeDirs...)`. This is today's environment, except that the host's read variable and
   its `credential.https://<host>.helper` entry are never written. With that entry gone, `GIT_CONFIG_KEY_0…n-1` stay
   contiguous and `GIT_CONFIG_COUNT=n`.
2. Append `WriteTokenEnvName(host)=<value>`.
3. Append the pair at index `n`: `credential.https://<host>.helper` = `""`. The empty value resets git's helper list
   for that URL, so no `~/.gitconfig` helper can answer first.
4. Append the pair at index `n+1`: `credential.https://<host>.helper` = `credentialHelper(host,
   WriteTokenEnvName(host))`.
5. Set `GIT_CONFIG_COUNT=n+2`.

The token value appears only in the environment, never in argv or in the helper string.

**The push command.** `runWrite` always runs `git -c core.hooksPath=/dev/null push --no-verify origin
refs/heads/<b>:refs/heads/<b>`. No repository hook can run, so a `pre-push` hook planted by `npm ci` never sees the
token.

**Refused local config.** Before pushing, `runWrite` refuses with `errPushConfigUnsafe` and runs no git if the
worktree's config sets any of these:

- `remote.origin.pushurl`;
- `url.*.pushInsteadOf`;
- `http.*.extraHeader`.

These are read with the §3.2 parser, which sees every section.

**When the push is rejected:**

- **Non-fast-forward.** `qa-auto/<code>` already exists on the remote, for example left by an earlier MR. Git's
  output contains `[rejected]` or `non-fast-forward`, and Push returns `errBranchExists`. Its message (§5.1) names the
  branch and the recovery step.
- **Authentication.** Git's output contains `HTTP Basic: Access denied` or ends in 401/403. Push returns
  `ErrWriteTokenRejected`.
- **Any other rejection** keeps today's sanitised `runError`.

### 3.4 Commit

`Pool.Commit` (`worktree.go:258-275`) keeps its arguments, and still validates the raw message (non-empty, ≤ 500
bytes). On a `gitlab` origin it then applies `glSafeCommit` and clips the result to 500 bytes on a rune boundary
before `git commit`. Hooks are already off (`worktree.go:270-272`).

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

**Project path.** It comes from the `parseHostURL` segments of the origin URL (or `product_repos.repo_url` in the
gate), with case preserved and `.git` stripped, and is escaped with `url.PathEscape` (`/` becomes `%2F`). Branch names
are validated by `validAutoBranch` and `ValidateBranch` before use.

**JSON shapes:**

```go
type glUser    struct{ ID int64 `json:"id"` }
type glMember  struct{ AccessLevel int `json:"access_level"`; State string `json:"state"` }
type glProject struct{ ID int64 `json:"id"`; MergeRequestsAccessLevel string `json:"merge_requests_access_level"` }
type glTokenSelf struct{ Active bool `json:"active"`; Revoked bool `json:"revoked"`; Scopes []string `json:"scopes"`; ExpiresAt string `json:"expires_at"` }
type glMR struct {
    IID int64 `json:"iid"`; SourceProjectID int64 `json:"source_project_id"`; TargetProjectID int64 `json:"target_project_id"`
    SourceBranch string `json:"source_branch"`; TargetBranch string `json:"target_branch"`
}
type glBranch struct{ Commit struct{ ID string `json:"id"` } `json:"commit"` }
```

### 4.2 Calls

The gate probe (§4.4) runs these calls in order, all with the write token:

| # | Call | Requirement | On failure |
|---|---|---|---|
| 1 | `GET /api/v4/personal_access_tokens/self` | `active && !revoked`, and `scopes` contains both `api` and `write_repository` | `ErrWriteTokenRejected` |
| 2 | `GET /api/v4/user` | — | gives the token user's `id` for call 4 |
| 3 | `GET /api/v4/projects/<escaped path>` | 200; `merge_requests_access_level != "disabled"` | gives the project `id` |
| 4 | `GET /api/v4/projects/<id>/members/all/<user id>` | 200; `access_level >= 30`; `state == "active"` | `ErrWriteTokenRejected` |

Call 1 works for project and group access tokens. Call 4 gives the **effective** level, including membership
inherited from parent groups. The `expires_at` value from call 1 is logged once a day per host, as `git host <h>:
write token expires <date>`.

`OpenPR` on a `gitlab` origin:

1. **Probe.** `PRWriteReady` for the origin (cached), which gives the project `id`.
2. **Validate, neutralise, clip.**
   - The raw title is validated as today: non-empty, ≤ 250 characters. The leading `-` rule exists only for `gh`
     argv and is not applied on GitLab.
   - Then `t := clip(glSafe(title), 255)` and `d := glSafe(body)`.
   - `clip` cuts to at most N bytes on a rune boundary.
3. **Create.** `POST /api/v4/projects/<id>/merge_requests` with `{source_branch: head, target_branch: base, title: t,
   description: d, remove_source_branch: true}`, using the numeric id from the probe. A 201 returns the URL per G5.
4. **Adopt.** On **409**, or on a timeout or 5xx from the POST (the MR may exist anyway), run one lookup:
   - Call `GET /api/v4/projects/<id>/merge_requests?state=opened&source_branch=<head>&target_branch=<base>`. The
     query is built with `url.Values`.
   - Also call `GET /api/v4/projects/<id>/repository/branches/<escaped head>`.
   - Accept exactly one MR where `source_project_id == target_project_id == id`, and only if the branch's `commit.id`
     equals the pushed head (`Pool.HeadSHA(ctx, wt)`, `automerge.go:18`). Comparing against the branch, which the
     tool's own push just set, avoids GitLab's asynchronous refresh of the MR `sha`.
   - In every other case, fail with `errMROpenConflict`. Its message names the leftover branch `qa-auto/<code>`.

### 4.3 Status mapping (both the gate and `OpenPR`)

| GitLab answer | Gate result | `OpenPR` (in a job) |
|---|---|---|
| 200/201 as required | ok | ok |
| 401, 403, 404, level/scope/state check failed | `ErrWriteTokenRejected` | `ErrWriteTokenRejected` |
| MR feature disabled | `ErrWriteTokenRejected` (reason "merge requests are disabled for this project") | — |
| 3xx | `ErrGitHostRedirected` | `ErrGitHostRedirected` |
| 409 on POST | — | the adoption lookup (§4.2) |
| 422 or other 4xx | `ErrWriteTokenRejected` | `errMRRefused` |
| 429, 5xx, transport error, timeout, body > 1 MiB, malformed JSON on a 2xx | `ErrGitHostUnreachable` | `ErrGitHostUnreachable` (after the adoption lookup, for a POST timeout or 5xx) |

### 4.4 Gate

```go
// githosts.go
type gateEntry struct{ projectID int64; err error; at time.Time }
var gateCache sync.Map            // key: strings.ToLower(host) + "/" + strings.Join(segs, "/") from parseHostURL, case-insensitive
var now = time.Now                // tests override
func PRWriteReady(ctx context.Context, repoURL string) error          // cached
func PRWriteReadyFresh(ctx context.Context, repoURL string) error     // skips the cache, then stores
func gitlabProjectID(ctx context.Context, repoURL string) (int64, error)
```

**`PRWriteReady` returns:**

- `nil` for a GitHub repo;
- `ErrNotGitHub` for a repo on no allowed host;
- `ErrNoWriteToken` when the host's write variable is empty;
- otherwise, the probe result (§4.2).

**Caching.** A success is kept for 5 minutes. A failure is kept for 30 seconds, so an epic batch hits a revoked
token or an outage at most once every 30 seconds. Expiry is judged with `now()`.

**Timeout.** The probe runs under its own `context.WithTimeout(ctx, 10*time.Second)`, with a 10-second client.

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
   - Replace with `"${1}" + zw + "${2}"` only when `${1}${2}` is one of GitLab's closing words:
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
| `"a /close b"` | unchanged |
| `"ping @alice"` | `"ping @​alice"` |
| `"Closes #12"` | `"Clos​es #12"` |
| `"closes #1, #2 and grp/p#3"` | `"clos​es #1, #2 and grp/p#3"` |
| `"Fixes issue #4"` | `"Fix​es issue #4"` |
| `"Resolves https://h/g/p/-/work_items/9"` | `"Resolv​es https://h/g/p/-/work_items/9"` |
| `"Fixes ABC-1"` | `"Fix​es ABC-1"` |
| `"fix the fixture"` | `"fix​ the fixture"` |
| `"#12 alone"` | unchanged (§9) |

§8 step 4 is the live check that GitLab acts on none of these outputs. As a second layer, §8 step 3 turns off
auto-close on the default branch.

## 5. Errors and placement

### 5.1 One table

| Go value | `Error()` text | Where | HTTP | JSON `code` | API / job message |
|---|---|---|---|---|---|
| `ErrNotGitHub` (existing) | unchanged | gate, Push, OpenPR | 409 | `not_github` | `errPRNeedsGitHub` (unchanged) |
| `ErrNoWriteToken` | `automation merge requests on this host need its write token` | gate, Push | 409 | `no_write_token` | "Automation merge requests on <host> need the write token QA_GIT_WRITE_TOKEN__<SLUG> (a GitLab Developer token with api and write_repository). If <host> is not a GitLab server, this tool cannot open merge requests there." |
| `ErrWriteTokenRejected` | `the git host refused the write token for this repository` | gate, Push, OpenPR | 409 | `write_token_rejected` | "The write token for <host> cannot open merge requests on this repository (expired, revoked, missing scope, wrong project or role below Developer, or merge requests disabled)." |
| `ErrGitHostRedirected` | `the git host redirected the API` | gate, OpenPR | 502 | `git_host_redirected` | "<host> redirected its API; a relative URL root or a proxy in front of GitLab is not supported." |
| `ErrGitHostUnreachable` | `the git host could not be reached` | gate, OpenPR | 502 | `git_host_unreachable` | "<host> could not be reached; try again later." |
| `errBranchExists` | `the branch already exists on the git host` | Push (job) | — | — | "qa-auto/<code> already exists on <host>. Delete that branch (and close its merge request, if any), then run the action again." |
| `errMROpenConflict` | `an open merge request from this branch is not the tool's` | OpenPR (job) | — | — | "An open merge request from qa-auto/<code> on <host> does not match this push; the branch is left in place. Close that merge request and delete the branch, then run the action again." |
| `errMRRefused` | `the git host refused the merge request` | OpenPR (job) | — | — | "<host> refused the merge request (<status>); the branch qa-auto/<code> is left in place." |
| `errPushConfigUnsafe` | `the worktree's git config redirects pushes` | Push (job) | — | — | "The automation repo's git config sets pushurl, pushInsteadOf or extraHeader; refusing to push with the write token." |
| `errNoOrigin` | `the worktree has no origin remote` | Push, OpenPR, Commit (job) | — | — | as `Error()` |
| any other error from the gate | — | API | 500 | `internal` | "internal error" |

Codes are mapped in one switch in `api/case_automation.go`, `gateErr(err) *caseErr`, using `errors.Is` in the order
of the table and defaulting to 500 `internal`. In a job, the machine reports the "API / job message" text in its
`fail` line.

### 5.2 Placement

- **`enqueueCaseAction`** (`case_automation.go:272`). The gate replaces the `not_github` row of the switch: it comes
  after `no_repo`, for `action != "run"`, as `r.gate(ctx, repoURL, false)`.
- **`epic_batches.go:410-413`.** The gate replaces the `IsGitHub` block, after `no_repo`.
- **Coded HTTP answers.** `handleCaseAction` (`case_automation.go:181-189`) and `gaosAutomation`
  (`gaos_automation.go:219-231`) now answer refusals with `writeCodedError(w, e.Status, e.Code, e.Msg)`, so GAOS
  gets the code. The `ActiveJobID` branch keeps its JSON shape and adds `"code"`.
- **Epic driver** (`epic_batches.go:599-606`). `git_host_unreachable`, `git_host_redirected`,
  `write_token_rejected` and `no_write_token` join the "nothing more this tick" branch. Each also sets the batch note
  to the message (one write per tick).

### 5.3 Re-check before publish

`poolRepo.Commit` (`case_automation.go:914`) first calls `r.gate(ctx, p.repo.RepoURL, true)`, uncached. If that fails,
the job fails at `StepPush` with the §5.1 message, before anything is committed or pushed. `Machine.publish`
(`machine.go:700-741`) calls Commit, then Push, then OpenPR, so a token that expired or was revoked while waiting
for approval is caught before any remote change.

## 6. Tests

Commands, run from `ai-backend/`:

```
gofmt -l internal/services/repopool internal/api     # prints nothing
go vet -mod=mod ./internal/services/repopool/... ./internal/api/...
go test -mod=mod ./internal/services/repopool/ -run 'GitLab|WriteToken|PRWriteReady|Origin|GlSafe|RunWrite|Push|OpenPRRefusesNonGitHubOrigin'
go test -mod=mod ./internal/api/ -run 'CaseCreateOnNonGitHub|CaseGate|EpicBatchGitLab|EpicDriverStops|SpecAutoMergeGitLab|GaosAutomationGate'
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
- `TestGitLabOpenPRCreates`: body fields, the numeric id in the path, the URL per G5.
- `TestGitLabOpenPRAdoptsOwnOn409`.
- `TestGitLabOpenPRAdoptsAfterPostTimeout`.
- `TestGitLabOpenPRRefusesForkOrOtherBranchHead`.
- `TestGitLabOpenPRStatusMessages`: 3xx, 401, 403, 404, 422, 429, 500 and timeout map as §4.3.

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
  - ok-then-cached for 5 minutes (via `now`);
  - failure cached for 30 seconds;
  - `PRWriteReadyFresh` bypassing the cache.

**New tests in `repopool/worktree_test.go`:**

- `TestOriginURLFromWorktreeFiles`, covering:
  - a `.git` directory;
  - a `.git` file with a relative `gitdir`;
  - absolute and relative `commondir`;
  - quoted and spaced values;
  - first `url` wins;
  - missing origin (`errNoOrigin`);
  - `[include` refused;
  - `pushurl` refused.
- `TestOriginKindTable`: one case per row of §3.2.
- `TestPushGitLabNoWriteTokenRunsNoGit`.
- `TestRunWriteEnvGitSeesOnlyWriteHelper`: runs a real `git config --get-all credential.https://example.com.helper`
  with the `runWrite` environment and expects exactly one, non-empty, value that names the write variable. It also
  checks that `GIT_CONFIG_KEY_0…COUNT-1` are contiguous and the token is not in argv.
- `TestPushIgnoresPrePushHook`: plants a failing `pre-push` hook through `core.hooksPath` in the repo config, pushes
  to a local bare remote through `runWrite`'s argv, and expects success with the hook not run.
- `TestPushRefusesUnsafeConfig`: `pushurl`, `pushInsteadOf` and `extraHeader`.
- `TestPushMapsNonFastForwardAndAuth`.
- `TestCommitGitLabAppliesGlSafeCommit`: a GitLab origin is neutralised; a GitHub origin is unchanged.
- `TestPushOpenPRGitHubUnchanged`: the GitHub origin still goes through `run` and `gh`.

**New tests in `api/`:**

- `TestCaseGateCodes` (`case_automation_test.go`): with a fake `prWriteReady`, every §5.1 API row gives its HTTP
  status and code through `handleCaseAction`. Accepted when the gate is ok.
- `TestGaosAutomationGateCode` (`gaos_automation_test.go`): the GAOS route answers 409 `no_write_token` with a
  `code`.
- `TestEpicBatchGitLabGate` (`epic_batches_test.go`): 409 `no_write_token` without a token; accepted with an ok
  fake gate.
- `TestEpicDriverStopsOnGateError` (`epic_batches_test.go`): one enqueue attempt per tick, and the batch note is set.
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
- Modify `githosts.go`: `WriteTokenEnvName`, the errors, `TokenValues`, `PRWriteReady`, `PRWriteReadyFresh`,
  `gateCache`, `now`.
- Modify `githosts_test.go`.
- Modify `repopool.go`: `runEnv`, `childEnvFor`, `credentialHelper(host, varName)`, `runWrite`.
- Modify `worktree.go`: `originURL`, `originKind`, `Push`, `OpenPR` and `Commit` dispatch.
- Modify `worktree_test.go`.
- Modify `probe.go`: the `credentialHelper` call site gets the read variable name.
- Modify `README.md`.

**`ai-backend/internal/api/`:**

- Modify `router.go`: the `prWriteReady` field and `gate` helper.
- Modify `case_automation.go`: the gate row, `gateErr`, `handleCaseAction` using `writeCodedError`, `poolRepo.Commit`
  re-check, the codes in the `caseErr.Code` comment at `:216`.
- Modify `gaos_automation.go`: `writeCodedError` on refusals.
- Modify `epic_batches.go`: the gate and the driver switch.
- Modify `spec_auto_merge.go`: check 1a.
- Modify `case_automation_test.go`, `gaos_automation_test.go`, `epic_batches_test.go`, `spec_auto_merge_test.go`,
  `monorepo_test.go`.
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
   - Turn off **Settings → Repository → "Auto-close referenced issues on default branch"**.
   - Make sure jobs on unprotected branches run only on isolated runners.
4. **Live check.**
   - `create-automation` on one case gives an MR from `qa-auto/<case>`, with the URL the tool built.
   - An MR whose title or description contains `/approve`, `@all`, `Closes #1`, `Closes issue #1` and `Fixes ABC-1`
     (put there through the case title) runs nothing, notifies nobody and links nothing.
   - Without the token, the action answers 409 `no_write_token`.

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
  - The code pushes only `qa-auto/*`, with hooks off and with push redirects refused.
  - It calls only the endpoints in §4.2.
  - `glSafe` keeps generated text from acting.
  - §8 step 3 bounds the rest: protected default branch, protected variables, protected tags and isolated runners.
- **R2. Manual merges.** Every spec MR on GitLab needs a person to merge it (G6). Accepted.
- **R3. Token expiry or revocation.** The token can expire or be revoked between enqueue and approval. Publish
  re-checks it uncached before committing (§5.3), so the job fails with `write_token_rejected` before any remote
  change. Within one publish (a few seconds), a revocation between push and POST leaves the branch. The job message
  names it and the recovery step.
- **R4. Push rejected.** On CE, a push of `qa-auto/<code>` can be rejected for three reasons:
  - The branch already exists, from an earlier MR. This gives `errBranchExists` with a recovery step.
  - Someone protected `qa-auto/*`. This gives an authentication or permission error, `write_token_rejected`.
  - A file is over the size limit. Git's sanitised error passes through.

  Push rules, such as checking the commit email, are an EE feature and are not considered.
- **R5. Half-done publish.** If the push succeeds and the MR cannot be created or adopted (422, a conflict, or
  unreachable after the adoption lookup), the branch stays on the remote. The job fails with a message that names
  `qa-auto/<code>` and the recovery step. A later attempt then hits `errBranchExists` until the branch is deleted.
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

If any of these fails, §4.5 or §4.2 changes before the implementation PR merges.

## 15. Round 2 triage

Prefixes: **rd** = readiness, **des** = design, **cb** = codebase-details, each followed by the finding's number in
its report. Severities are as the reviewers reported them.

| Finding | Sev | Disposition | Note |
|---|---|---|---|
| rd-1 `runWrite` index gap | Blocker | PROPOSE FIX | §3.3 `childEnvFor`, contiguous; `TestRunWriteEnvGitSeesOnlyWriteHelper` runs git |
| rd-2 origin dispatch incomplete | Major | PROPOSE FIX | §3.2 `originKind` table, fail closed |
| rd-3 `originURL` underspecified | Major | PROPOSE FIX | §3.2 algorithm, `readRegular`, `errNoOrigin`, cases in §6 |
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
| des-5 409 async race; non-fast-forward | Major | PROPOSE FIX | §4.2 branch head; §3.3 `errBranchExists` |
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
