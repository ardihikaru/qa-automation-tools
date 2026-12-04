package api

// CATALOG_EDITING.md: modules, sub-modules and features created or edited from the QA tool. Each
// change is a `catalog_edit` job: render the part file (knowledge.RenderCatalogEdit, round-trip
// gate), commit on a qa-auto/ branch, push, open a pull request, merge it at once (squash, branch
// deleted) and sync. State and history are kb_catalog_edits.
//
//	POST /api/products/{id}/knowledge/catalog/edits             {kind, …}  -> 202 {edit_id, job_id}
//	GET  /api/products/{id}/knowledge/catalog/edits[?entity_type=&code=&limit=] -> {edits:[…]}
//	GET  /api/products/{id}/knowledge/catalog/edits/{edit_id}            -> one edit
//	GET  /api/products/{id}/knowledge/{modules|submodules|features|stories|test-cases}/{code}/history -> {history:[…]}

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// JobTypeCatalogEdit is the job_runs type of a catalog edit.
const JobTypeCatalogEdit = "catalog_edit"

const catalogEditMaxDuration = 20 * time.Minute

// catalogGit is the git side of a catalog edit: a publish plus the merge (*repopool.Pool; tests fake it).
type catalogGit interface {
	publishGit
	HeadSHA(ctx context.Context, wt string) (string, error)
	MergePR(ctx context.Context, rootDir, prURL, sha string) error
	PRStatus(ctx context.Context, rootDir, prURL string) (repopool.PRState, error)
}

func (r *Router) catalogRepo() catalogGit {
	if g, ok := r.publishRepo().(catalogGit); ok {
		return g
	}
	return nil
}

// handleCatalogEdits serves catalog/edits[/{id}].
func (r *Router) handleCatalogEdits(w http.ResponseWriter, req *http.Request, pid int, rest []string, canWrite bool) {
	s := r.kb
	ctx := req.Context()
	switch {
	case len(rest) == 0 && req.Method == http.MethodGet:
		q := req.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		list, err := s.CatalogEdits(ctx, pid, q.Get("entity_type"), q.Get("code"), limit)
		respond(w, map[string]any{"edits": list}, err)
	case len(rest) == 0 && req.Method == http.MethodPost:
		if !canWrite {
			writeJSONError(w, http.StatusForbidden, "your role cannot change the knowledge base")
			return
		}
		var body knowledge.CatalogEditRequest
		if !decodeStrictJSON(w, req, 1<<14, &body) {
			return
		}
		r.startCatalogEdit(w, req, pid, &body)
	case len(rest) == 1 && req.Method == http.MethodGet:
		id, err := strconv.ParseInt(rest[0], 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		e, err := s.CatalogEdit(ctx, pid, id)
		if err != nil {
			writeKnowledgeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, e)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (r *Router) startCatalogEdit(w http.ResponseWriter, req *http.Request, pid int, body *knowledge.CatalogEditRequest) {
	ctx := req.Context()
	d := r.getDB()
	if d == nil || r.catalogRepo() == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "catalog editing is not available (database or REPO_POOL_DIR missing)")
		return
	}
	if r.caseAuto.draining.Load() {
		w.Header().Set("Retry-After", "30")
		writeJSONError(w, http.StatusServiceUnavailable, "the server is restarting; try again in a moment")
		return
	}
	if err := body.Validate(); err != nil {
		writeKnowledgeError(w, err)
		return
	}
	repo, err := loadAutomationRepo(ctx, d, pid)
	if err != nil {
		log.Printf("catalog edit: load repo: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if repo == nil {
		writeJSONError(w, http.StatusConflict, "the product has no automation repo")
		return
	}
	if !repopool.IsGitHub(repo.RepoURL) {
		writeJSONError(w, http.StatusConflict, errPRNeedsGitHub)
		return
	}
	if err := catalogEditGuard(ctx, r, repo.ID); err != nil {
		publishGuardError(w, err)
		return
	}
	// The ID to EN conversion runs before anything is queued: a failure saves nothing.
	original, err := r.kb.ConvertCatalogEdit(ctx, pid, body)
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	if err := body.Validate(); err != nil { // the English must still be a valid cell
		writeKnowledgeError(w, err)
		return
	}
	r.pubMu.Lock()
	defer r.pubMu.Unlock()
	if id, err := r.kb.ActivePublishJob(ctx, pid); err != nil {
		log.Printf("catalog edit: publish check: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	} else if id != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "a drafts publish is running for this product; wait for it to finish", "job_id": id})
		return
	}
	if running, err := r.kb.SyncRunning(ctx, pid); err != nil {
		log.Printf("catalog edit: sync check: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	} else if running {
		writeJSONError(w, http.StatusConflict, knowledge.ErrSyncRunning.Error())
		return
	}
	jobID := newJobID()
	editID, err := r.kb.QueueCatalogEdit(ctx, pid, jobID, userID(req), body, original)
	if errors.Is(err, knowledge.ErrEditActive) {
		active, _ := r.kb.ActiveCatalogEditJob(ctx, pid)
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "job_id": active})
		return
	}
	if err != nil {
		writeKnowledgeError(w, err)
		return
	}
	payload := map[string]interface{}{"product_id": pid, "edit_id": editID, "kind": body.Kind, "triggered_by": userID(req), "pr_url": ""}
	if _, err := r.enqueueJobID(jobID, JobTypeCatalogEdit, payload, true); err != nil {
		log.Printf("catalog edit: enqueue: %v", err)
		_ = r.kb.CatalogEditFailed(context.Background(), jobID, "the job could not be queued")
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"edit_id": editID, "job_id": jobID})
}

// catalogEditGuard: a catalog edit creates a branch, pushes, opens a pull request and merges it.
func catalogEditGuard(ctx context.Context, r *Router, repoID int) error {
	if err := publishGuard(ctx, r, repoID); err != nil {
		return err
	}
	return repoWriteAllowed(ctx, r.getDB(), repoID, RepoOpMerge)
}

func catalogEditBranch(code string, now time.Time) string {
	slug := strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			return c
		case c >= 'A' && c <= 'Z':
			return c + 'a' - 'A'
		}
		return '-'
	}, code)
	if len(slug) > 40 {
		slug = slug[:40]
	}
	if slug == "" {
		slug = "new"
	}
	return repopool.AutoBranchPrefix + "kb-edit-" + slug + "-" + now.UTC().Format("200601021504")
}

var editKindLabel = map[string]string{
	knowledge.EditModuleCreate: "add module", knowledge.EditModuleUpdate: "rename module", knowledge.EditSubmoduleCreate: "add sub-module",
	knowledge.EditSubmoduleUpdate: "rename sub-module", knowledge.EditFeatureCreate: "add feature", knowledge.EditFeatureUpdate: "update feature",
	knowledge.EditFeatureStatus: "set feature status", knowledge.EditStoryUpdate: "update story", knowledge.EditTestCaseUpdate: "update test case",
}

// runCatalogEdit is the catalog_edit job body.
func (r *Router) runCatalogEdit(id string, payload map[string]interface{}) {
	ctx, cancel := context.WithTimeout(context.Background(), catalogEditMaxDuration)
	defer cancel()
	defer registerJobCancel(id, cancel)()
	pid := intFrom(payload["product_id"])
	d := r.getDB()
	git := r.catalogRepo()
	var repo *automationRepo
	branch, wtLive := "", false
	ev := func(level, step, msg string) { r.addJobEvent(id, level, step, msg) }
	cleanup := func() {
		if git != nil && repo != nil && branch != "" && wtLive {
			cctx, c := context.WithTimeout(context.Background(), 2*time.Minute)
			defer c()
			if err := git.RemoveWorktree(cctx, repo.RootDir, branch); err != nil {
				log.Printf("job %s (%s): removing the worktree: %v", id, JobTypeCatalogEdit, err)
			}
			wtLive = false
		}
	}
	fail := func(err error, step string) {
		msg := r.caseAuto.redact.Redact(err.Error())
		ev("error", step, msg)
		if r.kb != nil {
			if e := r.kb.CatalogEditFailed(context.Background(), id, msg); e != nil {
				log.Printf("job %s: marking the catalog edit failed: %v", id, e)
			}
		}
		cleanup()
		r.finishJob(id, jobStatusFailed, caseauto.Clip(msg, 1000), nil)
		log.Printf("job %s (%s) failed: %s", id, JobTypeCatalogEdit, caseauto.Clip(msg, 200))
	}
	if d == nil || r.kb == nil || git == nil {
		fail(errors.New("catalog editing is not available (database or REPO_POOL_DIR missing)"), caseauto.StepPrepare)
		return
	}
	r.markJobRunning(id)
	edit, _, err := r.kb.CatalogEditOfJob(ctx, id)
	if err != nil {
		fail(err, caseauto.StepPrepare)
		return
	}
	var req knowledge.CatalogEditRequest
	if err := json.Unmarshal(edit.Request, &req); err != nil {
		fail(fmt.Errorf("reading the request: %w", err), caseauto.StepPrepare)
		return
	}
	if err := r.kb.CatalogEditRunning(ctx, id); err != nil {
		fail(err, caseauto.StepPrepare)
		return
	}
	if repo, err = loadAutomationRepo(ctx, d, pid); err != nil || repo == nil {
		if err == nil {
			err = errors.New("the product has no automation repo")
		}
		fail(err, caseauto.StepPrepare)
		return
	}
	if err := repoWriteAllowed(ctx, d, repo.ID, RepoOpCreateBranch); err != nil {
		fail(err, caseauto.StepPrepare)
		return
	}

	// The catalogue must be in sync with the default branch; if not, sync first and check again.
	user := str(payload, "triggered_by")
	for attempt := 0; ; attempt++ {
		if err := git.FetchOrigin(ctx, repo.RootDir); err != nil {
			fail(fmt.Errorf("fetching the automation repo failed: %w", err), caseauto.StepPrepare)
			return
		}
		head, err := git.RemoteHead(ctx, repo.RootDir, repo.DefaultBranch)
		if err != nil {
			fail(fmt.Errorf("reading %s failed: %w", repo.DefaultBranch, err), caseauto.StepPrepare)
			return
		}
		last, err := r.kb.LatestSyncCommit(ctx, pid)
		if err != nil {
			fail(err, caseauto.StepPrepare)
			return
		}
		if last == head {
			break
		}
		if attempt > 0 {
			fail(fmt.Errorf("the knowledge base could not catch up with %s (synced %.7s, head %.7s)", repo.DefaultBranch, last, head), caseauto.StepPrepare)
			return
		}
		ev("info", caseauto.StepPrepare, "the repo moved since the last sync; syncing first")
		if status, err := r.kb.SyncAndWait(ctx, pid, user); err != nil || status != "succeeded" {
			if err == nil {
				err = fmt.Errorf("the sync ended %s", status)
			}
			fail(fmt.Errorf("sync before the edit failed: %w", err), caseauto.StepPrepare)
			return
		}
	}

	branch = catalogEditBranch(req.Code+req.ModuleCode+req.PartCode, time.Now())
	if err := repopool.ValidateBranch(branch); err != nil || !strings.HasPrefix(branch, repopool.AutoBranchPrefix) {
		fail(errors.New("invalid branch"), caseauto.StepPrepare)
		return
	}
	ev("info", caseauto.StepPrepare, "preparing the worktree on branch "+branch)
	wt, err := git.AddWorktree(ctx, repo.RootDir, branch, repo.DefaultBranch)
	if err != nil {
		fail(fmt.Errorf("could not prepare the worktree: %w", err), caseauto.StepPrepare)
		return
	}
	wtLive = true

	// The catalogue lives in the automation project (sub_dir of a monorepo); git paths are repo-relative.
	proj := wt
	if repo.SubDir != "" {
		proj = filepath.Join(wt, filepath.FromSlash(repo.SubDir))
	}
	files, err := readDocsTree(proj)
	if err != nil {
		fail(fmt.Errorf("reading the catalogue failed: %w", err), caseauto.StepWrite)
		return
	}
	taken, err := r.kb.TakenCatalogCodes(ctx, pid)
	if err != nil {
		fail(err, caseauto.StepWrite)
		return
	}
	e := req.Edit()
	e.Taken, e.Now = taken, time.Now()
	res, err := knowledge.RenderCatalogEdit(files, e)
	if err != nil {
		fail(fmt.Errorf("the edit was refused: %w", err), caseauto.StepWrite)
		return
	}
	if err := writeCatalogFile(proj, res.File, res.Content); err != nil {
		fail(fmt.Errorf("writing %s failed: %w", res.File, err), caseauto.StepWrite)
		return
	}
	if err := r.kb.CatalogEditRendered(ctx, id, branch, res); err != nil {
		fail(err, caseauto.StepWrite)
		return
	}
	ev("info", caseauto.StepWrite, fmt.Sprintf("%s %s in %s; the parser reads it back as requested", editKindLabel[req.Kind], res.Code, res.File))

	title := fmt.Sprintf("docs(catalog): %s %s", editKindLabel[req.Kind], res.Code)
	if res.EntityType == knowledge.TypeSubmodule && res.After["name"] != "" && req.Kind == knowledge.EditSubmoduleUpdate {
		title = fmt.Sprintf("docs(catalog): rename sub-module to %s", clipTitle(res.After["name"]))
	}
	ev("info", caseauto.StepPush, "committing and pushing "+branch)
	if err := git.Commit(ctx, wt, title, []string{(&poolRepo{repo: repo}).repoPath(res.File)}); err != nil {
		fail(fmt.Errorf("commit failed: %w", err), caseauto.StepPush)
		return
	}
	sha, err := git.HeadSHA(ctx, wt)
	if err != nil {
		fail(fmt.Errorf("reading the commit failed: %w", err), caseauto.StepPush)
		return
	}
	if err := repoWriteAllowed(ctx, d, repo.ID, RepoOpPush); err != nil {
		fail(err, caseauto.StepPush)
		return
	}
	if err := git.Push(ctx, wt, branch); err != nil {
		fail(fmt.Errorf("push failed: %w", err), caseauto.StepPush)
		return
	}
	ev("info", caseauto.StepPR, "opening the pull request")
	if err := repoWriteAllowed(ctx, d, repo.ID, RepoOpOpenPR); err != nil {
		fail(err, caseauto.StepPR)
		return
	}
	prURL, err := git.OpenPR(ctx, wt, repo.DefaultBranch, branch, title, r.catalogEditPRBody(ctx, user, &req, res))
	if err != nil {
		fail(fmt.Errorf("opening the pull request failed: %w", err), caseauto.StepPR)
		return
	}
	r.setJobPayload(id, "pr_url", prURL)
	if err := r.kb.CatalogEditOpened(context.Background(), id, prURL); err != nil {
		log.Printf("job %s: recording the pull request: %v", id, err)
	}
	ev("info", caseauto.StepPR, "pull request opened: "+prURL)

	// The local branch goes with the worktree; then gh merges from the clone (default branch checked out).
	cleanup()
	if err := repoWriteAllowed(ctx, d, repo.ID, RepoOpMerge); err != nil {
		fail(err, caseauto.StepPR)
		return
	}
	ev("info", caseauto.StepPR, "merging the pull request (squash) and deleting its branch")
	if err := git.MergePR(ctx, repo.RootDir, prURL, sha); err != nil {
		fail(fmt.Errorf("merging the pull request failed (it stays open: %s): %w", prURL, err), caseauto.StepPR)
		return
	}
	mergeSHA := ""
	if st, err := git.PRStatus(ctx, repo.RootDir, prURL); err == nil && st.State == "MERGED" {
		mergeSHA = st.MergeCommit
	}
	if err := r.kb.CatalogEditMerged(context.Background(), id, mergeSHA); err != nil {
		log.Printf("job %s: recording the merge: %v", id, err)
	}
	ev("info", caseauto.StepPR, "merged "+mergeSHA)

	// Sync so the QA tool shows the change, then keep the Indonesian text that was typed.
	ev("info", caseauto.StepDone, "syncing the knowledge base")
	status, err := r.kb.SyncAndWait(ctx, pid, user)
	switch {
	case err != nil || status != "succeeded":
		if err == nil {
			err = fmt.Errorf("the sync ended %s", status)
		}
		msg := "merged, but the sync after it failed: " + err.Error() + "; press Sync"
		ev("warn", caseauto.StepDone, msg)
		_ = r.kb.CatalogEditNote(context.Background(), id, msg)
	default:
		if row, _, err := r.kb.CatalogEditOfJob(context.Background(), id); err == nil {
			if err := r.kb.StoreEditOriginals(context.Background(), pid, row); err != nil {
				ev("warn", caseauto.StepDone, "keeping the Indonesian text failed: "+err.Error())
			}
		}
	}
	ev("info", caseauto.StepDone, "done")
	r.finishJob(id, jobStatusCompleted, "", map[string]interface{}{"pr_url": prURL, "branch": branch, "code": res.Code, "merge_sha": mergeSHA})
	log.Printf("job %s (%s) completed: %s merged", id, JobTypeCatalogEdit, res.Code)
}

func clipTitle(s string) string {
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// catalogEditPRBody lists before and after, and the author. It passes the redactor.
func (r *Router) catalogEditPRBody(ctx context.Context, userID string, req *knowledge.CatalogEditRequest, res *knowledge.CatalogEditResult) string {
	author := "the QA tool"
	if d := r.getDB(); d != nil && userID != "" {
		var name string
		if err := d.QueryRow(ctx, `SELECT COALESCE(NULLIF(full_name, ''), username) FROM users WHERE id = ?`, userID).Scan(&name); err == nil && name != "" {
			author = name
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Catalogue change made in the QA tool by %s: **%s** `%s` in `%s`.\n\n", author, editKindLabel[req.Kind], res.Code, res.File)
	b.WriteString("| Field | Before | After |\n| --- | --- | --- |\n")
	keys := map[string]bool{}
	for k := range res.Before {
		keys[k] = true
	}
	for k := range res.After {
		keys[k] = true
	}
	var ks []string
	for k := range keys {
		if res.Before[k] != res.After[k] {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	cell := func(s string) string {
		if s == "" {
			return "—"
		}
		return strings.ReplaceAll(s, "|", "\\|")
	}
	for _, k := range ks {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", k, cell(res.Before[k]), cell(res.After[k]))
	}
	b.WriteString("\nThe QA tool merges this pull request itself and deletes the branch (CATALOG_EDITING.md). Dates are WIB. The generated columns refresh with `npm run catalog:report`.\n")
	return r.caseAuto.redact.Redact(b.String())
}
