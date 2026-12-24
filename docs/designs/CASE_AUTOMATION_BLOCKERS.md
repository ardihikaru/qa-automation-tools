# Automation blockers of a test case

Status: implemented (2026-12-25), on the maintainer's direct request. Components: ai-backend, dashboard.

## Problem
A planned or draft test case gives no sign of whether it can be automated now. `reason_category` holds one value, exists only for cases of the catalog, and goes stale. A job started for a blocked case costs AI time and ends with nothing.

## Decision
Each case that is not automated can hold an **automation review**: a list of blockers. An empty list means "reviewed, nothing blocks it". No review means nobody looked yet. The three states are shown apart.

- One blocker is `{kind, ref, detail}`. A case can have up to 12.
- `kind` is a closed list (`knowledge.BlockerKinds`): `role`, `credential`, `data`, `unsafe`, `external`, `defect`, `not_deployed`, `dependency`, `environment`, `tooling`, `unclear`, `decision`.
- `ref` (optional, 100 characters) names the role, pull request or defect. `detail` (300 characters) says what is missing.
- A missing page object, client or fixture is **not** a blocker: a job writes those.

## Storage
Table `kb_case_automation_reviews`, one row per case, apart from `kb_test_cases`, so a knowledge sync never overwrites it. `scenario_hash` is the text that was reviewed; when the scenario changes, the review is shown as outdated. The row follows a draft that is published and is deleted with a deleted draft.

An automated case shows no blockers, even when a row still exists.

## API (`/api/products/{id}/knowledge`)
| Route | Method | Notes |
|---|---|---|
| `test-cases/{code}/automation-review` | PUT | `{blockers: [...]}` replaces the list, `{blockers: null}` removes the review. `canWrite` |
| `test-cases/automation-reviews` | POST | `{reviews: [{code, blockers}]}`, 1 to 500, one transaction; answers `{saved, missing}`. `canWrite` |
| `test-cases?blocker=` | GET | `any`, `none`, `unreviewed` or a kind; only cases that are not automated |

Test case items carry `automation_review: {blockers, reviewed_by_name, reviewed_at, stale} | null`.

## Dashboard
The test case list has a **Blockers** column with one chip per blocker (the detail is the tooltip) and a filter kept in the URL (`?blocker=`). The test case page lists every blocker with its detail; writers add and remove them.

## Not included
Blockers do not stop **Create automation** or **Automate epic**. They inform the person who starts it.

## Related fix
A repo clone or checkout is refused with 409 while a job of the product is queued or running. `SyncBranches` removes every clean worktree it does not list, which includes the worktree of a running `case_create` job.
