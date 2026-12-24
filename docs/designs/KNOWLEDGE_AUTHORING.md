# Knowledge authoring: stories and test cases, drafts explained, AI story composer

Status: Implemented. Author: ardihikaru (drafted by Claude). Components: ai-backend, dashboard. Date: 2026-12-04.
Depends on [CATALOG_EDITING.md](CATALOG_EDITING.md) (the auto-merged edit pipeline this extends) and [KNOWLEDGE_TRANSLATION.md](KNOWLEDGE_TRANSLATION.md) (EN as the canonical language, ID side table, drafts and their publish).

## Overview
Four gaps on the Knowledge page are closed:
1. **Features are easy to add.** The Modules and Features tabs have a visible "New feature" button with a module picker. Before, the only entry point was a hover-only icon on each module row. Row actions also stay visible on touch screens.
2. **Published stories and test cases can be edited.** Before, only local `L-` drafts could be edited, and synced rows answered 409 "managed by repo".
3. **Both languages stay in step.** A writer types in English or Indonesian:
   - Indonesian is converted to English and kept as the `original` ID text. This already worked.
   - English now queues the EN→ID translation as soon as it is saved, for drafts, story details and merged catalogue edits.
4. **AI story composer.** A writer describes a story in detail. The AI proposes everything listed under "AI story composer" below, the writer edits it, and submitting creates the drafts.

## Editing synced stories and test cases
Two catalogue edit kinds are added. Both use the `catalog_edit` job unchanged: the epic file is rendered, a PR is opened on a `qa-auto/` branch and merged at once (squash), then a sync runs. History works as described in CATALOG_EDITING.md.

| Kind | Body | Rewrites |
|---|---|---|
| `story_update` | `{code: US-…, story: {text, feature_codes[]}, lang}` | The story bullet. Its feature links are re-rendered only when the codes change. |
| `test_case_update` | `{code: TC-…, test_case: {story_code, scenario, polarity, level, priority, status, spec_paths[], reason_category, reason_detail}, lang}` | The case row. The checkbox follows the status. `story_code` must be a story of the same epic file. |

- **Renderer:** `knowledge.renderTestCatalogEdit` (`catalog_edit_tc.go`), reached through `RenderCatalogEdit`.
- **Round-trip gate:** the rendered result must add no Problem, leave every other entity of the snapshot unchanged, and read the edited entity back exactly as requested. A no-op edit is refused.
- **Text format:** story text and scenarios may span several lines. They are written with `<br>`, and `|` is escaped in a case cell.
- **Codes:** only published codes are accepted (`US-…`, `TC-…`). Drafts keep `PUT stories|test-cases/{code}`.
- **History:** `GET knowledge/{stories|test-cases}/{code}/history`. `kb_catalog_edits.entity_type` gains `story` and `test_case`.
- **ID input:** text typed in Indonesian (`lang: id`) is converted to English with line breaks kept. After the sync, `StoreEditOriginals` keeps it as the `original` ID `text` or `scenario`.

## Drafts (what the dashboard's "i" explains)
- **What it is.** A draft is a story or test case that exists only in the QA tool. Its code starts with `L-`, and it is not yet in the automation repo's catalogue.
- **Why have drafts.** New items can be written and reviewed without touching the repo, whether they come from a person, the AI composer or GAOS. Several drafts are batched into one reviewed PR, and a bad idea is cheap to throw away.
- **Impact while it is a draft.**
  - The draft is visible, searchable, editable and deletable in the QA tool. It cannot be run or automated until it is published: that needs a `TC-` code (the run and create-automation routes answer 409 `draft`), and the lists, the drawer and the pages say so.
  - It is not in the repo, the GAOS catalogue or the catalogue reports.
  - Its `L-` code changes when it is published.
  - It is locked while its publish runs. Once the pull request is open it can still be edited, but the merge replaces the draft with the repo version; the edit dialog warns about that.
  - A case draft's story must be of the same epic (400 otherwise). Moving a draft story to another epic moves its draft cases too.
- **How it stops being a draft.**
  1. Open Drafts for its epic and press Publish. Codes are assigned (`US-`/`TC-`), and a PR is opened. This PR is **not** auto-merged.
  2. A human merges the PR, and the next sync runs.
  3. `ReconcilePublications` re-keys the draft. Its results, translations, description, flow and case links move to the repo code, a flow that names the draft case now names the repo code, and the old URL answers `moved_to` (the dashboard follows it).
- A case draft with no story gets an automatic story when it is published. Blockers are listed before publishing.

## Story details and case links
Two new pieces of data are kept only in the QA tool. The sync never writes them, and they are not part of the repo catalogue.

**`kb_stories.description` and `kb_stories.flow_mermaid` (migration).**
- `description` is how the story works.
- `flow_mermaid` is the testing flow, a Mermaid flowchart.
- `description` is a translatable story field: `translatable[story] = text, description`. The background translator therefore covers it.
- `CleanMermaid` accepts only `flowchart|graph <dir>` with no `click` statement, init directive, `href=` or script. "Click Save" in a label is fine. The dashboard renders it with `securityLevel: 'strict'`.

**`kb_story_case_links (product_id, story_code, case_code, reason)`.**
- A story reuses an existing test case of another story. The case keeps its own `story_code`, so the catalogue's one-story-per-case rule holds.
- The story item lists these cases as `linked_cases`, each with a `link_reason`. The case item lists the stories as `linked_from_stories`.

**`PUT knowledge/stories/{code}/details`** with `{lang, description, flow_mermaid, links: [{code, reason}]}`:
- Works on drafts and synced stories.
- An ID description is converted to English, and the ID text is kept as `original`.

**Publishing.** `rekey` copies the description and flow to the repo row and moves the links. Deleting a draft removes its links.

## AI story composer
**`POST knowledge/stories/compose`** takes `{lang, epic_code, text, feature_codes}` and saves nothing.
- It calls `ai.Service.ChatMessages` through `Syncer.SetComposer`. That is ai-manager pinned to claude-v3 with its default model, feature `knowledge-story-compose`, and a `call` conversation. The call is bounded by `AI_TIMEOUT_SECONDS`.
- **Context sent to the model:**
  - the epic
  - the features
  - the story as typed
  - up to 200 existing active cases (40,000 characters at most): the epic's cases first, then the cases of stories that share a feature
- **The reply** is one JSON object: `{story_text, description, flow_mermaid, linked_cases: [{code, reason}], new_cases: [{scenario, polarity, level, priority, reason}]}`. The API adds `ref` (`NEW-n`) to each new case and `notes` (what was left out).
  - All of it is in English. An Indonesian story is translated.
  - The flow marks the cases it checks: an existing `TC-…` code, or `NEW-n` for a proposed case.
- **Checks:**
  - `linked_cases` keeps only codes the model was given, so an invented code is dropped.
  - Enum values of new cases are normalized. At most 12 new cases are asked for, and at most 15 are kept.
  - The flow must pass `CleanMermaid`.
  - An unparseable or refused reply is retried once, with the reason it was refused. If the flow alone is still invalid, the rest of the proposal is returned without it, with a note. A failed call or a second unusable reply answers 502, and a model that does not answer in time 504; each says which it was.

**`POST knowledge/stories/compose/submit`** takes `{submit_key, epic_code, text, feature_codes, description, flow_mermaid, links, new_cases}`. This is the reviewed and edited proposal, in English. `submit_key` is one random id per opened composer, sent with every attempt: a retry after a lost answer returns the story of the first attempt (`kb_compose_submits`), and a 409 names that story if the content was changed in between.
- One transaction creates:
  - a story draft `L-S<hex10>` with its details and links
  - one `planned` case draft `L-C<hex10>` per new case, pointing at that story. A case sent with its `ref` replaces that `NEW-n` in the flow with its draft code
- EN→ID translation is then queued.
- The response is the story (201).

## Writing a test case by hand
**New test case** (Knowledge header) or **Add test case** on a story (page and drawer), which fills in the epic and the story. The code is filled in (`L-C<hex10>`), the epic must be picked, and an untouched `Given / When / Then` skeleton is refused by the form and the API. The composer, the draft, the details and the catalogue edit dialogs ask before they close with unsaved input.

## Translation
`Syncer.queueTranslation(pid)` calls `Translator.Trigger`, which returns at once, after these saves:
- a draft save (`SaveDraft`)
- `UpdateStoryDetails`
- `SubmitComposedStory`

A merged catalogue edit is already followed by a sync, and the sync triggers the translator. A field typed in Indonesian keeps its `original`. An English change makes the stored ID stale, and the next run translates it again. `attachI18N` skips a field whose key is not in the item, so a list row without `description` is not flagged stale.

## Target files
- `ai-backend/internal/db/migrations.go`, `internal/db/skipif_test.go`
- `ai-backend/internal/services/knowledge/`: `catalog_edit_tc.go` (new), `catalog_edit.go`, `catalog_edit_store.go`, `story_compose.go` (new), `query.go`, `publish.go`, `i18n.go`, `sync.go`, and their tests
- `ai-backend/internal/api/`: `knowledge_authoring.go` (new), `knowledge.go`, `knowledge_catalog_edit.go`; `cmd/server/main.go`
- `dashboard/src/views/knowledge/`: the tabs, pages, `EntityPanel`, `CatalogEditModal`, `CatalogActions`, `DraftModal`, `DraftsPanel`, `KnowledgeView`, `api.ts`, plus the new `InfoTip`, `StoryComposer`, `MermaidDiagram` and `StoryDetailsModal`; the `mermaid` dependency, loaded on demand

## Failure modes
| Failure | Result |
|---|---|
| The AI is not configured | 503 |
| The model or gateway fails, or the reply is unusable twice | 502, nothing saved |
| The model does not answer within `AI_TIMEOUT_SECONDS` | 504, nothing saved |
| An invalid flow on submit or details | 400 |
| A gate refusal | The job fails, the PR is never opened, and the history shows the reason |
| A story's description while translation is off | It stays English only |
