# AUTOMATION_PRIVATE_FILES: edit the automation repo's git-ignored private files on the server

*   **Author:** (drafted by Claude)
*   **Status:** Rev 2. Rev 1 had one zero-context security review (C=1 H=3 M=4 L=2); resolved in section 9.
*   **Depends on:** [CONFIGURATION_AND_SECRETS.md](CONFIGURATION_AND_SECRETS.md) (`realAdmin`, `config_audit`), [PRODUCT_REPOS_AUTOMATION_ROLE.md](PRODUCT_REPOS_AUTOMATION_ROLE.md) (`is_automation`), repopool (`ResolveDir`, `FixOwner`).

## 1. Problem

An automation repo keeps its test accounts in git-ignored files under `test-data/private/` (for example `credentials.json`: `[{role, username, password}]`). `case_run` executes in the automation repo's clone in the repo pool, so those files must exist in that clone. Today someone has to ssh into the server to create or change them.

## 2. Goal and non-goals

**Goal.** On the product page an Admin lists, opens, creates, edits and deletes the files of `test-data/private/` in the product's automation repo clone in the pool. The next run uses them.

**Non-goals.** Masking or sealing the content (the content is shown in full, by decision of the product owner; see section 5). Editing tracked files. Any other directory. Syncing the files to other clones (`case_run` uses only the clone). Case-automation worktrees are the exception: `Prepare` links each git-ignored private file of the clone into the worktree (`LinkPrivateFilesSub`, relative symlink, never a copy), so a generated spec sees the same accounts.

## 3. Decisions

1.  **Location.** `<repoPool.ResolveDir(repo.ProjectDir())>/test-data/private/`, the same directory tree the executor gets as `repo_dir`. Every file operation is done in `repopool` (`privatefiles.go`, Linux only) relative to a directory fd opened segment by segment with `openat(O_DIRECTORY|O_NOFOLLOW)` from the clone: a symlinked `test-data` or `private` (or a swap after the check) fails with `ELOOP`/`ENOTDIR` instead of escaping. Files are opened, created (`O_CREAT|O_EXCL|O_NOFOLLOW`), renamed (`renameat`) and removed (`unlinkat`) through that fd only.
2.  **File names.** `^[A-Za-z0-9][A-Za-z0-9._-]{0,59}$`, no `..` (a name never starts with `.`, so temp files `.tmp-*` can never be addressed). At most 50 files in the directory (create refused above that). Read-only (listed, can be opened, never written or deleted): `README.md` and `*.example.json` (tracked templates). Any other name is an editable private file.
3.  **Content.** UTF-8 text, at most 256 KiB. A `.json` file must parse as JSON before it is saved (400 naming the parse position, never the content).
4.  **Writing.** Under the pool's per-clone lock (the one checkout/sync take; waits at most 10 s). The target must be git-ignored and untracked (`git check-ignore -q` succeeds and `git ls-files --error-unmatch` fails), else 409 `not_ignored`. Temp file `.tmp-<random>` mode 0600, `fsync`, then `fchown` of the temp fd to `REPO_POOL_OWNER` **before** `renameat`, so the file appears already readable by the executor; a failed `fchown` while an owner is configured fails the PUT (500) and removes the temp. An existing target that is not a regular file is refused. Delete: same lock, regular file only, untracked only.
5.  **Who.** Every route, including the listing and reading, requires `realAdmin` (role Admin, not impersonated). So the Service account and impersonated sessions never see the content, and DevOps does not either.
6.  **Audit.** New `configstore.Store.RecordAudit(ctx, actor, scope, key, action)` and action `view`. Each content read (`view`), write (`set`) and delete (`clear`) adds a `config_audit` row: scope `repo:<repo id>` (the directory belongs to the clone, which several products could share), key `private_file:<name>` (≤ 73 characters, never clipped). Never the content.
7.  **No automation repo, or the clone is missing from the pool** → `409 no_repo`.

## 4. API (`internal/api/private_files.go`, routed from `products.go`)

| Method | Path | Body | Answer |
|---|---|---|---|
| GET | `/api/products/{id}/private-files` | — | `{automation_repo:{id,name}, dir:"test-data/private", files:[{name, size, modified_at, read_only}]}` |
| GET | `/api/products/{id}/private-files/{name}` | — | `{name, content, read_only, modified_at}` |
| PUT | `/api/products/{id}/private-files/{name}` | `{content}` | file view; creates or replaces |
| DELETE | `/api/products/{id}/private-files/{name}` | — | 204 |

Timestamps are RFC3339 UTC. Handlers run under a 20 s context deadline. PUT bodies go through `decodeStrictJSON` with a 300 KiB cap; errors are fixed strings per type (`content is not valid JSON`, `content is not UTF-8 text`, `content is larger than 256 KiB`) and never echo content. Responses carry `Cache-Control: no-store`.

## 5. Security notes

*   The content (passwords of SUT **staging** accounts) is shown to real Admins. That is the product owner's explicit choice; the risk is the same as an Admin with ssh to the server.
*   No content in logs, errors or audit rows. Responses carry `Cache-Control: no-store`.
*   Path confinement: the name rule plus `filepath.Join` on a resolved directory, and `Lstat` on the target. The directory itself comes from `ResolveDir`, which already confines to the pool root through symlinks.

## 6. Dashboard

`dashboard/src/views/products/PrivateFilesCard.tsx`, shown on the product page for Admin only. File content lives only in the editor modal's state (cleared on close; no drafts, no client cache, never in the URL). It has a file list (name, size, modified, read-only badge), an editor modal (textarea, monospace; JSON validated client-side before save), "New file" (name + optional "start from template" of an `*.example.json`), and delete with confirmation.

## 7. Automation repo (separate PR)

`credentialFilePath()` returns `test-data/private/credentials.json` when that file exists, else `credentials.<TEST_ENV>.json`, so runs on the server use the file edited here and developer machines are unchanged.

## 8. Tests

Go (repopool, temp git repos): name rule, read-only names, symlinked `test-data` and symlinked target refused, tracked or not-ignored name refused, write mode 0600, 50-file cap, delete. API: role checks (DevOps, impersonated Admin → 403), no repo → 409, JSON validation with an error that contains none of the content. Dashboard: `tsc --noEmit`, `npm run build`.

## 9. Review resolution (round 1)

SEC-1 → decision 1 (fd-relative, `O_NOFOLLOW` per segment). SEC-2 → decision 4 (ignored and untracked). SEC-3 → decision 4 (pool lock). SEC-4 → decision 4 (`fchown` before rename, fail when it fails). SEC-5 → decision 6 (audit scope `repo:<id>`). SEC-6 → decision 6 (`RecordAudit`, `view`, names ≤ 60). SEC-7 → accepted: the executor always runs with `TEST_ENV=staging` and the product owner wants `credentials.json` on the server to win; the file only exists in the server clone. SEC-8 → 50-file cap, body cap, fixed error strings. SEC-9 → section 6. SEC-10 → RFC3339 and a 20 s deadline.
