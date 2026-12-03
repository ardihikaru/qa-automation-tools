# Catalog editing: modules, sub-modules and features from the QA tool

Status: Implemented. Author: ardihikaru (drafted by Claude). Components: ai-backend, dashboard. Date: 2026-12-04.
Depends on [PRODUCT_KNOWLEDGE_SYNC.md](PRODUCT_KNOWLEDGE_SYNC.md) (the catalogue and its sync), [KNOWLEDGE_TRANSLATION.md](KNOWLEDGE_TRANSLATION.md) (ID to EN conversion, the draft write-back this reuses) and [MODULE_CHECKLIST_EXPORT.md](MODULE_CHECKLIST_EXPORT.md) (the `Prod since` and `Periode pelaksanaan` columns).

## Overview
The module catalogue (`docs/modules/<Part>-*.md` in the product's automation repo) was read-only in the QA tool. You edited it in git, then pressed Sync. This feature lets a writer create and edit modules, sub-modules and features, and change a feature's release status, from the Knowledge page. Each change is written to the repo in English, as one pull request that the QA tool **merges at once** (squash) and whose branch it deletes. Then it syncs, so the change shows up in the QA tool. Every change has a history entry that links to its pull request and merge commit.

## Rules
- **The repo is English.** A change typed in Indonesian (`lang: "id"`) is converted to English with the draft converter (`Translator.draftToEnglish`, the translation model through ai-manager) before rendering. After the merge and sync, the typed text is stored in `kb_translations` as the `original` ID text of that field, so the ID view shows what was typed. Existing Bahasa names are left as they are until someone edits them. Only text that differs from what is stored is converted: an edit form sends unchanged fields back as stored, and a Bahasa name in the repo must not be translated by an edit of the notes. The converter is told the writer declared Indonesian (`declared_lang`); if the model still answers `en`, it is asked once more with that pointed out, because the live test showed Haiku taking a short Indonesian note with English words for English.
- **Status dates are set by the server, in WIB (UTC+7).** Changing the status sets the dates:
  - `PROD` or `DEV-DONE`: `Status as of` becomes today's WIB date when the status changes. A status action with the same status re-confirms it, so it also sets today.
  - Any other status: `Status as of` becomes `—`.
  - `PROD` with an empty `Prod since`: set to the current WIB month (`YYYY-MM`).
  - Leaving `PROD`: `Prod since` is cleared, because the repo's checker allows it only on `PROD`.
  - A form update that keeps the status keeps the date.
- **Cells** are one line, have no `|` (the repo's `scripts/test-catalog.mjs` splits cells on every pipe), and follow the Legend's formats:
  - `Periode pelaksanaan`: `YYYY-MM` or `YYYY-MM..YYYY-MM`.
  - `Prod since`: also `<YYYY-MM` or `?`.
  - The status cell is the Legend's emoji followed by the token, for example ``🟢 `PROD` ``.
- **Generated columns** (`Epics`, `Stories`, `TCs`, `Automated`) are left empty on a new row and kept as they are on an edit. `npm run catalog:report` refreshes them.
- **Codes:**
  - A new module is the next free `<Part>NN` of its part. A new feature is the next free `<Module>.NN`. Both skip codes still in the database, including removed ones.
  - A sub-module has no row of its own. It is the Sub-module cell of its features, and its code is `submoduleCode(module, name)`.
  - Creating a sub-module creates its first feature. Renaming one rewrites that cell in every row of the module whose cell has the same name (case-insensitive), so its code changes. The history keeps the old code.
- **Formatting.** The edited table is re-aligned the way prettier aligns markdown tables, using `string-width` display widths (emoji are 2 columns wide). Re-aligning an unchanged real catalogue table gives the same bytes. `_Features:_ N` under a module heading is updated on a create.

## Round-trip gate
`knowledge.RenderCatalogEdit(files, CatalogEdit)` (`catalog_edit.go`) renders the edit, then parses the result with the real parser (`testCatalog.Parse`). It refuses with a `*GateError`, and nothing is committed, unless both hold:
- The edit adds no Problem, compared by file and message.
- The parts are unchanged, and the modules and features equal the expected ones field by field (source lines ignored).

## Data
`kb_catalog_edits` (a new migration) holds one row per requested change:

| Column | Meaning |
|---|---|
| `id`, `product_id` | |
| `kind` | `module_create`, `module_update`, `submodule_create`, `submodule_update`, `feature_create`, `feature_update` or `feature_status` |
| `entity_type` | `module`, `submodule` or `feature` |
| `entity_code` | Empty until the job renders a create |
| `old_code` | The sub-module code before a rename |
| `request` | JSON of the input, in English |
| `original` | JSON of the ID text typed, per field |
| `lang` | |
| `before`, `after` | JSON of the fields |
| `state` | `queued`, `running`, `merged` or `failed` |
| `error`, `branch`, `pr_url`, `merge_sha`, `job_id`, `created_by`, `created_at`, `finished_at` | |

Index `(product_id, entity_type, entity_code, created_at)`. The history of a feature also lists the status changes the sync saw (`kb_feature_status_history`).

## Job `catalog_edit`
`api/knowledge_catalog_edit.go`, modelled on `drafts_publish` and logged to `job_events`. One job runs per product at a time; a second request answers 409. The steps:
1. **Guard.** `repoWriteAllowed` for `create_branch`, then `push`, then `open_pr`, then `merge`, each just before its step.
2. **Sync first.** No sync may be running. `FetchOrigin`. If the default branch head is not the last synced commit, the job runs a sync, waits for it and checks again.
3. **Branch.** `qa-auto/kb-edit-<code>-<UTC yyyymmddhhmm>` in a worktree from the default branch.
4. **Render.** `readDocsTree`, `TakenCodes` for the module and feature codes, then `RenderCatalogEdit`, which writes one file.
5. **Pull request.** `Commit`, `Push`, `OpenPR` (the body lists before→after and the author), then `MergePR`: `gh pr merge --squash --delete-branch --match-head-commit <sha>`. The product repo has no branch protection and auto-merge is off, so the merge is direct. `merge_sha` comes from `PRStatus`.
6. **Sync.** A sync runs, so the QA tool reads the change. After it succeeds, the ID originals are stored.

On failure the row is `failed` with the error and, if one was opened, the PR link. If the merge itself failed, the PR stays open for a human. The worktree is always removed. A job left behind by a restart is failed by `FailOrphanedJobs`; nothing is resumed.

## API
All routes are under `/api/products/{id}/knowledge/`. Writing needs `canWrite`.

| Route | Answers |
|---|---|
| `POST catalog/edits` with `{kind, part_code?, module_code?, code?, name?, feature?: {submodule, name, repo_entry, status, status_as_of, prod_since, dev_period, evidence, notes}, lang?: "en"\|"id"}` | 202 `{edit_id, job_id}`. 400 for a bad input, 403, 409 while an edit, a publish or a sync runs, 503 with no DB or repo pool. |
| `GET catalog/edits?entity_type=&code=&limit=` | `{edits: [CatalogEdit]}`, newest first |
| `GET catalog/edits/{id}` | one edit |
| `GET {modules\|submodules\|features}/{code}/history` | `{history: [{source: "edit"\|"sync", at, kind?, state?, by?, before?, after?, pr_url?, merge_sha?, commit_sha?, sync_id?, status?, prev_status?, error?}]}`, newest first. For a sub-module it also matches `old_code`. |

`CatalogEdit` is `{id, kind, entity_type, entity_code, old_code, state, error, lang, before, after, original, branch, pr_url, merge_sha, job_id, created_by, created_by_name, created_at, finished_at}`. Times are UTC RFC 3339; the dashboard shows them in the system timezone (WIB). Features in `tree` and `features` carry `updated_at`, the time the row last changed (UTC).

## Dashboard
- **Modules tab.** A writer gets:
  - "New module" (choose the part), "New sub-module" (on a module) and "New feature" (on a module or a sub-module);
  - an edit (pencil) button and a history (clock) button on each module, sub-module and feature row.
- **Feature rows** (Modules tab, Features tab and the feature page):
  - The status chip opens a menu of the statuses, which sends `feature_status` after a confirmation.
  - The row shows "as of <date>" and "updated <WIB time>".
- **The form dialog** has the language toggle (default: the user's language). After submit it follows the job until the edit is merged or failed, then shows the PR link and refreshes the page.
- **The history dialog** lists who, when (WIB), before→after, and links to the PR and merge commit. Sync entries link to the commit.

## Failure modes
| Failure | Result |
|---|---|
| The repo moved since the last sync | The job syncs first |
| Gate refusal (an invalid cell, or a parse problem) | `failed`, nothing pushed |
| Push or PR failure | `failed`; the remote branch may exist |
| Merge refused (a conflict, or the head moved) | `failed` with the open PR link; a human merges or closes it |
| Translation off with `lang=id` | 503 before anything is queued |
