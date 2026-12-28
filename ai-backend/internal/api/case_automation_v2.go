package api

// CASE_AUTOMATION_AGENT.md: the backend side of the v2 (role-based) case_create machine.
// enqueueCaseAction decides agent_version (agentVersionFor); these are the v2 adapters the
// caseauto machine uses: caseauto.RepoV2 on poolRepo (pinned read-only worktrees, guarded role
// writes, the catalog write, commit of exact files), caseauto.CheckRunner on executorRunner
// (case_check), the catalog renderer (knowledge.RenderCaseAutomated), the case's web routes
// (navigation map) and the per-product queue (decision 10).

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// agentVersionFor is decision 2: a new create (not an update) of a product whose automation repo
// holds .qa-tool/case-agent.json on its default branch in the pool runs the v2 machine. The
// answer comes from the pool's last fetch; any doubt (not cloned, unknown branch) is v1.
func (r *Router) agentVersionFor(ctx context.Context, repo *automationRepo, action string) int {
	if action != "create-automation" || r.repoPool == nil || repo == nil {
		return 1
	}
	p := caseauto.ManifestPath
	if repo.SubDir != "" {
		p = repo.SubDir + "/" + p
	}
	if r.repoPool.HasFile(ctx, repo.RootDir, "origin/"+repo.DefaultBranch, p) {
		return caseauto.AgentVersion2
	}
	return 1
}

// productRepoNames are the names of the product's repos that are cloned in the pool and were
// verified (Manifest.Check's productRepos).
func (r *Router) productRepoNames(ctx context.Context, d *db.DB, pid int) ([]string, error) {
	rows, err := d.Query(ctx, `SELECT name, root_dir FROM product_repos WHERE product_id = ? AND last_verified_at IS NOT NULL ORDER BY id`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, root string
		if err := rows.Scan(&name, &root); err != nil {
			return nil, err
		}
		if r.repoPool == nil {
			continue
		}
		if abs, err := r.repoPool.ResolveDir(root); err == nil && isGitCheckout(abs) {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// isGitCheckout reports whether abs is a clone (a real .git, not a symlink).
func isGitCheckout(abs string) bool {
	fi, err := os.Lstat(filepath.Join(abs, ".git"))
	return err == nil && fi.Mode()&os.ModeSymlink == 0
}

// productRepo is one product repo, looked up by name for a read-only checkout.
type productRepo struct {
	RootDir, SubDir, DefaultBranch string
}

func loadProductRepoByName(ctx context.Context, d *db.DB, pid int, name string) (*productRepo, error) {
	var pr productRepo
	var id int
	var legacy string
	err := d.QueryRow(ctx, `SELECT r.id, r.root_dir, r.sub_dir, p.branch FROM product_repos r JOIN products p ON p.id = r.product_id WHERE r.product_id = ? AND r.name = ?`, pid, name).
		Scan(&id, &pr.RootDir, &pr.SubDir, &legacy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("repo %s is not a repo of the product", name)
	}
	if err != nil {
		return nil, err
	}
	pr.DefaultBranch = legacy
	if err := d.QueryRow(ctx, `SELECT branch FROM product_repo_branches WHERE repo_id = ? AND is_default = 1`, id).Scan(&pr.DefaultBranch); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if pr.DefaultBranch == "" {
		pr.DefaultBranch = "main"
	}
	return &pr, nil
}

// ---- caseauto.RepoV2 on poolRepo ----

func (p *poolRepo) ProjectDir(ws caseauto.Workspace) string { return p.project(ws).Dir }

func (p *poolRepo) PrepareReadOnly(ctx context.Context, job caseauto.Job, key, name, branch, sha string) (caseauto.ReadOnlyCheckout, error) {
	pr, err := loadProductRepoByName(ctx, p.d, job.ProductID, name)
	if err != nil {
		return caseauto.ReadOnlyCheckout{}, err
	}
	if branch == "" {
		branch = pr.DefaultBranch
	}
	pool := p.r.repoPool
	if sha == "" {
		if err := pool.FetchOrigin(ctx, pr.RootDir); err != nil {
			return caseauto.ReadOnlyCheckout{}, err
		}
	}
	slug := repopool.ReadOnlySlug(job.Case.Code, key)
	wt, got, err := pool.AddReadOnlyWorktree(ctx, pr.RootDir, slug, branch, sha)
	if err != nil && sha != "" {
		// A resume: the recorded commit may need a fetch first.
		if ferr := pool.FetchOrigin(ctx, pr.RootDir); ferr == nil {
			wt, got, err = pool.AddReadOnlyWorktree(ctx, pr.RootDir, slug, branch, sha)
		}
	}
	if err != nil {
		return caseauto.ReadOnlyCheckout{}, err
	}
	return caseauto.ReadOnlyCheckout{Dir: repopool.ProjectDir(wt, pr.SubDir), SHA: got, Branch: branch}, nil
}

func (p *poolRepo) CleanupReadOnly(ctx context.Context, job caseauto.Job, repos map[string]string) {
	for key, name := range repos {
		pr, err := loadProductRepoByName(ctx, p.d, job.ProductID, name)
		if err != nil {
			continue
		}
		if err := p.r.repoPool.RemoveReadOnlyWorktree(ctx, pr.RootDir, repopool.ReadOnlySlug(job.Case.Code, key)); err != nil {
			// Logged, not an event: an event would change the ended job's phase.
			log.Printf("job %s: the read-only checkout of %s was not removed: %s", job.ID, key, p.r.caseAuto.redact.Redact(err.Error()))
		}
	}
}

// WriteRoleFile is the adapter guard (§6.2): it re-checks the role table and the protected floor
// itself (caseauto.WriteGuard), then writes inside the worktree only, never through a symlink.
func (p *poolRepo) WriteRoleFile(ws caseauto.Workspace, role string, g caseauto.GuardScope, rel string, data []byte) error {
	if err := caseauto.WriteGuard(role, rel, len(data), g); err != nil {
		return fmt.Errorf("refusing to write %s: %v", rel, err)
	}
	return writeConfinedFile(p.project(ws), rel, data)
}

// WriteRoleInsert is the adapter guard of an INSERT (§6.5): it re-checks WriteGuardInsert on the
// added bytes, that the file on disk is still base (nothing changed it since the reply was
// resolved) and that data only adds lines to it, then writes inside the worktree only.
func (p *poolRepo) WriteRoleInsert(ws caseauto.Workspace, role string, g caseauto.GuardScope, rel string, base, data []byte) error {
	if err := caseauto.WriteGuardInsert(role, rel, len(data)-len(base), g); err != nil {
		return fmt.Errorf("refusing to write %s: %v", rel, err)
	}
	abs, err := confined(p.project(ws), rel)
	if err != nil {
		return err
	}
	// The file must be a regular file (never a symlink) that still holds exactly base.
	fi, err := os.Lstat(abs)
	if err != nil {
		return fmt.Errorf("refusing to write %s: %v", rel, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to write %s: not a regular file", rel)
	}
	cur, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	if !bytes.Equal(cur, base) {
		return fmt.Errorf("refusing to write %s: the file changed since the INSERT was applied", rel)
	}
	if err := caseauto.OnlyInserted(string(base), string(data)); err != nil {
		return fmt.Errorf("refusing to write %s: %v", rel, err)
	}
	// Write a temporary file beside it and rename it into place, so a crash never leaves the
	// (possibly large) file truncated.
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".qa-insert-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), abs)
}

// DeleteRoleFile deletes one existing role file after the same guard as WriteRoleFile, inside
// the worktree only, never through a symlink.
func (p *poolRepo) DeleteRoleFile(ws caseauto.Workspace, role string, g caseauto.GuardScope, rel string) error {
	if err := caseauto.WriteGuard(role, rel, 0, g); err != nil {
		return fmt.Errorf("refusing to delete %s: %v", rel, err)
	}
	abs, err := confined(p.project(ws), rel)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to delete %s: not a regular file", rel)
	}
	return os.Remove(abs)
}

var catalogFileRe = regexp.MustCompile(`^docs/test-catalog/[A-Za-z0-9._/-]+\.md$`)

// WriteCatalog writes an existing epic file of the catalog; nothing else.
func (p *poolRepo) WriteCatalog(ws caseauto.Workspace, epicFile string, data []byte) error {
	if !catalogFileRe.MatchString(epicFile) || strings.Contains(epicFile, "..") || strings.Contains(epicFile, "//") {
		return fmt.Errorf("refusing to write %s: only docs/test-catalog/*.md", epicFile)
	}
	return writeCatalogFile(p.project(ws).Dir, epicFile, data)
}

func (p *poolRepo) ReadDocs(ws caseauto.Workspace) (map[string][]byte, error) {
	return readDocsTree(p.project(ws).Dir)
}

func (p *poolRepo) ReadAt(ws caseauto.Workspace, sha, rel string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return p.r.repoPool.ShowFile(ctx, p.repo.RootDir, sha, p.repoPath(rel), 1<<20)
}

func (p *poolRepo) DiffStatFiles(ctx context.Context, ws caseauto.Workspace, rels []string) (string, error) {
	return p.r.repoPool.DiffStat(ctx, ws.Dir, p.repoPaths(rels))
}

// CommitFiles commits exactly rels (the job's files and the epic file), after the same gate as Commit.
func (p *poolRepo) CommitFiles(ctx context.Context, ws caseauto.Workspace, message string, rels []string) error {
	if !repopool.IsGitHub(p.repo.RepoURL) {
		if err := p.r.gate(ctx, p.repo.RepoURL, true); err != nil {
			return err
		}
	}
	return p.r.repoPool.Commit(ctx, ws.Dir, message, p.repoPaths(rels))
}

func (p *poolRepo) repoPaths(rels []string) []string {
	out := make([]string, len(rels))
	for i, r := range rels {
		out[i] = p.repoPath(r)
	}
	return out
}

// ---- caseauto.CheckRunner on executorRunner ----

func (e *executorRunner) Check(ctx context.Context, ws caseauto.Workspace, checks, files []string, emit func(level, step, msg string)) (caseauto.CheckResult, error) {
	dir := ws.Dir
	if e.subDir != "" {
		dir = filepath.Join(dir, filepath.FromSlash(e.subDir))
	}
	hostDir, err := e.r.repoPool.HostPath(e.r.caseAuto.hostPool, dir)
	if err != nil {
		return caseauto.CheckResult{}, err
	}
	params, err := executor.CaseCheckParams(hostDir, checks, files)
	if err != nil {
		return caseauto.CheckResult{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, e.r.executorTimeout)
	defer cancel()
	run, err := e.r.executor.Submit(rctx, executor.SubmitRequest{JobID: e.jobID, Type: executorRunTypes["case_check"], Params: params})
	if err != nil {
		return caseauto.CheckResult{}, err
	}
	final, err := e.r.executor.Wait(rctx, run.ID, 2*time.Second, func(u *executor.Run) {
		for _, ev := range u.Events {
			emit(ev.Level, "", ev.Message) // the machine names the step (context, check, catalog)
		}
	})
	if err != nil {
		return caseauto.CheckResult{}, err
	}
	if final.Status == executor.StatusFailed {
		return caseauto.CheckResult{}, fmt.Errorf("playwright-executor: %s", final.Error)
	}
	res, err := executor.ParseCheckResult(final.Result)
	if err != nil {
		return caseauto.CheckResult{}, err
	}
	out := caseauto.CheckResult{ExitCode: res.ExitCode}
	for _, c := range res.Checks {
		out.Checks = append(out.Checks, caseauto.CheckOutcome{Name: c.Name, OK: c.OK, Errors: c.Errors, Tail: c.Tail})
	}
	return out, nil
}

// ---- the catalog renderer, the case's routes, the product queue ----

type catalogRenderer struct{}

func (catalogRenderer) RenderAutomated(files map[string][]byte, code string, specPaths []string) (string, []byte, error) {
	res, err := knowledge.RenderCaseAutomated(files, code, specPaths)
	if err != nil {
		return "", nil, err
	}
	return res.File, res.Content, nil
}

type navRoutes struct{ d *db.DB }

// CaseRoutes returns the web routes linked to the case in the navigation map (direct links
// first: scenario, spec; then through the story's features).
func (n navRoutes) CaseRoutes(ctx context.Context, job caseauto.Job) ([]caseauto.CaseRoute, error) {
	rows, err := n.d.Query(ctx, `SELECT r.app, r.path, r.page_objects, MIN(CASE l.source WHEN 'spec' THEN 0 WHEN 'scenario' THEN 1 ELSE 2 END) AS link_rank
		FROM nav_links l JOIN nav_routes r ON r.product_id = l.product_id AND r.route_key = l.route_key
		WHERE l.product_id = ? AND l.ref_type = 'case' AND l.ref = ? AND r.surface = 'web'
		GROUP BY r.route_key, r.app, r.path, r.page_objects ORDER BY link_rank, r.path LIMIT 20`, job.ProductID, job.Case.Code)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []caseauto.CaseRoute
	for rows.Next() {
		var rt caseauto.CaseRoute
		var po []byte
		var rank int
		if err := rows.Scan(&rt.App, &rt.Path, &po, &rank); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(po, &rt.PageObjects)
		out = append(out, rt)
	}
	return out, rows.Err()
}

type productQueue struct{ d *db.DB }

// BlockingJob is decision 10: the oldest v2 case_create of the product, older than this job,
// that has not ended.
func (q productQueue) BlockingJob(ctx context.Context, job caseauto.Job) (string, error) {
	var created time.Time
	if err := q.d.QueryRow(ctx, `SELECT created_at FROM job_runs WHERE id = ?`, job.ID).Scan(&created); err != nil {
		return "", err
	}
	var id string
	err := q.d.QueryRow(ctx, `SELECT id FROM job_runs WHERE type = 'case_create' AND status IN ('queued', 'running') AND id <> ?
		AND CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED) = ?
		AND CAST(COALESCE(JSON_EXTRACT(payload, '$.agent_version'), 1) AS UNSIGNED) = 2
		AND (created_at < ? OR (created_at = ? AND id < ?))
		ORDER BY created_at, id LIMIT 1`, job.ID, job.ProductID, created, created, job.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
