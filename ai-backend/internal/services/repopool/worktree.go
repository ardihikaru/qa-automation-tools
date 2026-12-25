package repopool

// Automation worktree helpers (CASE_AUTOMATION.md decision 3 and section 5): a throw-away worktree
// of the automation repo on its own branch (qa-auto/<code>), a node_modules link to the main
// clone, a local commit, and the two write-class steps (push, pull request).
//
// These helpers do NOT decide whether a write is allowed: the caller (internal/api) must pass
// repoWriteAllowed(RepoOpPush / RepoOpOpenPR) before Push and OpenPR. Every path is confined to
// the pool, every command runs without a shell, and the generated file is the only thing added.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// AutoBranchPrefix is the namespace of every branch the case automation creates.
const AutoBranchPrefix = "qa-auto/"

// AutoWorktreeKeep is how long after its last commit or checkout SyncBranches leaves an automation
// worktree alone: longer than a job can wait for its product (72 h) and then for an approval.
const AutoWorktreeKeep = 7 * 24 * time.Hour

// usedSince reports whether the worktree's HEAD moved after t (its reflog is written when the
// worktree is added and at every commit). When that cannot be told, the worktree counts as used.
func usedSince(ctx context.Context, clone, wt string, t time.Time) bool {
	out, err := run(ctx, wt, []string{clone, wt}, 10*time.Second, "git", "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
	if err != nil {
		return true
	}
	fi, err := os.Stat(strings.TrimSpace(out))
	return err != nil || fi.ModTime().After(t)
}

var (
	prURLRe      = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`)
	authStatusRe = regexp.MustCompile(`returned error: 40[13]`)
	repoPathRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// ErrNothingToCommit is returned by Commit when none of the paths differ from HEAD. Its text holds
// "nothing to commit", the marker the case automation checkpoint treats as "already committed".
var ErrNothingToCommit = errors.New("nothing to commit: the files equal HEAD")

// AutoBranch returns the branch name for a case code (lower case).
func AutoBranch(code string) string { return AutoBranchPrefix + strings.ToLower(code) }

// AutoJobBranch is the branch of one case_create job (CASE_AUTO_PR.md §3): the case's branch plus
// a UTC timestamp, so a job that pushed checkpoints and failed never blocks the next job's push.
func AutoJobBranch(code string, now time.Time) string {
	return AutoBranch(code) + "-" + now.UTC().Format("20060102150405")
}

func validAutoBranch(b string) error {
	if !strings.HasPrefix(b, AutoBranchPrefix) {
		return inputErr("not an automation branch")
	}
	return ValidateBranch(b)
}

// lockWait takes the directory lock, retrying while another operation holds it (a sync or a
// verify is short; a second case job should wait instead of failing).
func (p *Pool) lockWait(ctx context.Context, key string, max time.Duration) (func(), error) {
	deadline := time.Now().Add(max)
	for {
		unlock, err := p.lock(key)
		if err == nil {
			return unlock, nil
		}
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// FetchOrigin runs `git fetch --prune origin` in the clone at rel. It changes only remote-tracking
// refs. (SyncBranches is deliberately not used: it would remove clean worktrees it does not know.)
func (p *Pool) FetchOrigin(ctx context.Context, rel string) error {
	abs, err := p.ResolveDir(rel)
	if err != nil {
		return err
	}
	unlock, err := p.lockWait(ctx, abs, 2*time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	if !isGitRepo(abs) {
		return inputErr("the repo is not cloned yet")
	}
	_, err = run(ctx, abs, []string{abs}, 90*time.Second, "git", "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*")
	return err
}

// AddWorktree creates the worktree for branch (qa-auto/...) from origin/base next to the clone at
// rootDir and returns its absolute path. A leftover worktree and local branch of the same name (a
// failed earlier job) are removed first; both are ours by the qa-auto/ prefix.
func (p *Pool) AddWorktree(ctx context.Context, rootDir, branch, base string) (string, error) {
	return p.addWorktree(ctx, rootDir, branch, base, false)
}

// ContinueWorktree is AddWorktree for a branch that already exists on origin: a case_create job
// continuing the open pull request of an earlier job (CASE_AUTO_PR.md §3.1). The worktree starts
// at origin/<branch>, so the next push is a fast-forward; when the branch's worktree is still
// there and checked out on it, it is kept and reset to origin/<branch> instead of being created
// again. A branch missing on origin is an error.
func (p *Pool) ContinueWorktree(ctx context.Context, rootDir, branch, base string) (string, error) {
	return p.addWorktree(ctx, rootDir, branch, base, true)
}

func (p *Pool) addWorktree(ctx context.Context, rootDir, branch, base string, cont bool) (string, error) {
	if err := validAutoBranch(branch); err != nil {
		return "", err
	}
	if err := ValidateBranch(base); err != nil {
		return "", err
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return "", err
	}
	wt, err := p.ResolveWorktreeDir(rootDir, Slug(branch))
	if err != nil {
		return "", err
	}
	unlock, err := p.lockWait(ctx, abs, 2*time.Minute)
	if err != nil {
		return "", err
	}
	defer unlock()
	sd := []string{abs, wt}
	if !isGitRepo(abs) {
		return "", inputErr("the repo is not cloned yet")
	}
	if _, err := run(ctx, abs, sd, 10*time.Second, "git", "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+base); err != nil {
		return "", inputErr("branch " + base + " not found on origin")
	}
	start := "origin/" + base
	if cont {
		if _, err := run(ctx, abs, sd, 10*time.Second, "git", "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+branch); err != nil {
			return "", inputErr("branch " + branch + " not found on origin")
		}
		start = "origin/" + branch
		if p.reuseWorktree(ctx, wt, branch) {
			return wt, nil
		}
	}
	if _, err := os.Lstat(wt); err == nil {
		if _, err := run(ctx, abs, sd, 30*time.Second, "git", "worktree", "remove", "--force", wt); err != nil {
			return "", err
		}
	}
	_, _ = run(ctx, abs, sd, 20*time.Second, "git", "worktree", "prune")
	if _, err := run(ctx, abs, sd, 10*time.Second, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if _, err := run(ctx, abs, sd, 20*time.Second, "git", "branch", "-D", branch); err != nil {
			return "", err
		}
	}
	// A new job branch must not track origin/<base>: its upstream is its own branch on origin (set
	// by the first push), so git never compares it against the default branch ("diverged").
	add := []string{"worktree", "add"}
	if !cont {
		add = append(add, "--no-track")
	}
	add = append(add, "-b", branch, wt, start)
	if _, err := run(ctx, abs, sd, 60*time.Second, "git", add...); err != nil {
		return "", err
	}
	p.FixOwner(filepath.Dir(wt))
	return wt, nil
}

// reuseWorktree keeps the existing worktree wt of branch: it must be a pool worktree checked out on
// branch; it is then reset to origin/<branch> and cleaned of untracked files (ignored files such as
// the node_modules link stay). False means "create it again".
func (p *Pool) reuseWorktree(ctx context.Context, wt, branch string) bool {
	if fi, err := os.Lstat(wt); err != nil || !fi.IsDir() {
		return false
	}
	if p.checkWorktree(wt) != nil {
		return false
	}
	// An interrupted ResolveRebase leaves a detached HEAD and a marker of the earlier job.
	if p.RecoverResolve(ctx, wt, branch) != nil {
		return false
	}
	sd := []string{wt}
	head, err := run(ctx, wt, sd, 10*time.Second, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(head) != branch {
		return false
	}
	if _, err := run(ctx, wt, sd, 30*time.Second, "git", "reset", "--hard", "origin/"+branch); err != nil {
		return false
	}
	if _, err := run(ctx, wt, sd, 30*time.Second, "git", "clean", "-fd"); err != nil {
		return false
	}
	return true
}

// BranchAddedFiles lists the files the worktree's HEAD adds over origin/base (git diff
// --diff-filter=A from the merge base), repo-relative with forward slashes. A job continuing an
// earlier job's pull request treats them as its own (CASE_AUTO_PR.md §3.1).
func (p *Pool) BranchAddedFiles(ctx context.Context, wt, base string) ([]string, error) {
	return p.branchFiles(ctx, wt, base, "A")
}

// BranchModifiedFiles is BranchAddedFiles for the existing files the branch changes. They are not
// the job's own; the pull request body names them.
func (p *Pool) BranchModifiedFiles(ctx context.Context, wt, base string) ([]string, error) {
	return p.branchFiles(ctx, wt, base, "M")
}

func (p *Pool) branchFiles(ctx context.Context, wt, base, filter string) ([]string, error) {
	if err := ValidateBranch(base); err != nil {
		return nil, err
	}
	if err := p.checkWorktree(wt); err != nil {
		return nil, err
	}
	out, err := run(ctx, wt, []string{wt}, 20*time.Second, "git", "diff", "--name-only", "--no-renames", "--diff-filter="+filter, "origin/"+base+"...HEAD")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}

// OpenWorktree returns the path of an existing automation worktree (resume after a restart).
func (p *Pool) OpenWorktree(rootDir, branch string) (string, error) {
	if err := validAutoBranch(branch); err != nil {
		return "", err
	}
	wt, err := p.ResolveWorktreeDir(rootDir, Slug(branch))
	if err != nil {
		return "", err
	}
	if fi, err := os.Lstat(wt); err != nil || !fi.IsDir() {
		return "", inputErr("the worktree is gone")
	}
	return wt, nil
}

// LinkNodeModules points <worktree>/node_modules at the clone's node_modules with a relative
// symlink (valid on the host and in the backend container). It does nothing and returns false
// when the clone has none or the worktree already has one.
func (p *Pool) LinkNodeModules(rootDir, wt string) (bool, error) {
	return p.LinkNodeModulesSub(rootDir, "", wt)
}

// LinkNodeModulesSub is LinkNodeModules for an automation project in subDir of the checkout (a
// monorepo): <clone>/<subDir>/node_modules is linked as <wt>/<subDir>/node_modules.
func (p *Pool) LinkNodeModulesSub(rootDir, subDir, wt string) (bool, error) {
	if err := ValidateSubDir(subDir); err != nil {
		return false, err
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return false, err
	}
	if err := p.checkWorktree(wt); err != nil {
		return false, err
	}
	src := filepath.Join(abs, filepath.FromSlash(subDir), "node_modules")
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return false, nil
	}
	proj := filepath.Join(wt, filepath.FromSlash(subDir))
	if fi, err := os.Lstat(proj); err != nil || !fi.IsDir() {
		return false, nil // the project directory is not in this branch
	}
	dst := filepath.Join(proj, "node_modules")
	// The link is a symlink, and a "node_modules/" ignore rule matches directories only: exclude the
	// link through the clone's info/exclude so it never shows up as an untracked file.
	pattern := "/node_modules"
	if subDir != "" {
		pattern = "/" + strings.Trim(filepath.ToSlash(subDir), "/") + "/node_modules"
	}
	if _, err := os.Lstat(dst); err == nil {
		// An existing link (a reused worktree) still gets the exclusion.
		return false, excludeFromGit(wt, pattern)
	}
	rel, err := filepath.Rel(proj, src)
	if err != nil {
		return false, err
	}
	if err := os.Symlink(rel, dst); err != nil {
		return false, err
	}
	return true, excludeFromGit(wt, pattern)
}

// excludeFromGit adds pattern (one line, anchored at the worktree root) to the info/exclude file of
// the worktree's common git directory, once. info/exclude is never committed or pushed.
func excludeFromGit(wt, pattern string) error {
	// Locate the common git directory shared by the clone and all its worktrees.
	_, common, err := gitDirs(wt)
	if err != nil {
		return err
	}
	// info/exclude may not exist yet in a fresh clone.
	info := filepath.Join(common, "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	path := filepath.Join(info, "exclude")
	// Skip the write when the pattern is already listed.
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) == pattern {
			return nil
		}
	}
	// Append the pattern, starting on a new line when the file does not end with one.
	line := pattern + "\n"
	if len(b) > 0 && b[len(b)-1] != '\n' {
		line = "\n" + line
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// checkWorktree makes sure wt is a real directory inside the pool, under a ".branches" area.
func (p *Pool) checkWorktree(wt string) error {
	root, err := filepath.EvalSymlinks(p.Root)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(wt)
	if err != nil {
		return inputErr("worktree not found")
	}
	if !strings.HasPrefix(real, root+string(os.PathSeparator)) || !strings.Contains(real, BranchesSuffix+string(os.PathSeparator)) {
		return inputErr("path is not a pool worktree")
	}
	return nil
}

// HostPath is the path of a pool-relative or in-pool absolute path as seen from another process
// that mounts the pool at hostRoot. p is under the backend's pool root.
func (p *Pool) HostPath(hostRoot, abs string) (string, error) {
	if !filepath.IsAbs(hostRoot) {
		return "", inputErr("the pool host directory must be absolute")
	}
	root, err := filepath.EvalSymlinks(p.Root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", inputErr("path escapes pool")
	}
	return filepath.Join(hostRoot, rel), nil
}

// learnedPathRe is the one dot-path a commit may name: a learned policy file of the learning loop
// (LEARNING_LOOP.md decision 9). Every other path must start with a letter or a digit.
var learnedPathRe = regexp.MustCompile(`^\.claude/rules/learned-[a-z0-9-]{1,60}\.md$`)

func validRepoRel(paths []string) error {
	if len(paths) == 0 {
		return inputErr("no paths")
	}
	for _, f := range paths {
		if learnedPathRe.MatchString(f) {
			continue
		}
		if len(f) > 300 || !repoPathRe.MatchString(f) || strings.Contains(f, "..") || strings.Contains(f, "//") {
			return inputErr("invalid repo path")
		}
	}
	return nil
}

// DiffStat stages paths in the worktree and returns `git diff --cached --stat` (clipped).
func (p *Pool) DiffStat(ctx context.Context, wt string, paths []string) (string, error) {
	if err := p.checkWorktree(wt); err != nil {
		return "", err
	}
	if err := validRepoRel(paths); err != nil {
		return "", err
	}
	sd := []string{wt}
	if err := addPaths(ctx, wt, sd, paths); err != nil {
		return "", err
	}
	return run(ctx, wt, sd, 20*time.Second, "git", "diff", "--cached", "--stat")
}

// stageable drops the paths that are neither on disk nor in the index. A job file deleted in the
// worktree is staged (as a deletion) by the first add; once that deletion is committed the path is
// gone from both, and `git add -- <path>` would fail with "pathspec did not match any files".
func stageable(ctx context.Context, wt string, sd, paths []string) ([]string, error) {
	tracked := map[string]bool{}
	if len(paths) > 0 {
		out, err := run(ctx, wt, sd, 20*time.Second, "git", append([]string{"-c", "core.quotePath=false", "ls-files", "--"}, paths...)...)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(out, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				tracked[l] = true
			}
		}
	}
	var keep []string
	for _, rel := range paths {
		if _, err := os.Lstat(filepath.Join(wt, filepath.FromSlash(rel))); err == nil || tracked[rel] {
			keep = append(keep, rel)
		}
	}
	return keep, nil
}

// addPaths stages the stageable paths; none left is not an error (nothing to stage).
func addPaths(ctx context.Context, wt string, sd, paths []string) error {
	keep, err := stageable(ctx, wt, sd, paths)
	if err != nil || len(keep) == 0 {
		return err
	}
	_, err = run(ctx, wt, sd, 20*time.Second, "git", append([]string{"add", "--"}, keep...)...)
	return err
}

// Commit stages paths and commits them locally. Hooks are off and the author is fixed. On a GitLab
// origin the message passes through glSafeCommit, and a Commit whose file and message HEAD already
// holds (an earlier attempt of the same publish) is a no-op (GITLAB_MERGE_REQUESTS.md §3.4).
func (p *Pool) Commit(ctx context.Context, wt, message string, paths []string) error {
	if err := p.checkWorktree(wt); err != nil {
		return err
	}
	if err := validRepoRel(paths); err != nil {
		return err
	}
	if strings.TrimSpace(message) == "" || len(message) > 500 {
		return inputErr("invalid commit message")
	}
	kind, host, err := originKindOf(wt)
	if err != nil {
		return wrapHost(err, host, "", 0)
	}
	if kind == originRefused {
		return ErrNotGitHub
	}
	sd := []string{wt}
	if err := addPaths(ctx, wt, sd, paths); err != nil {
		return err
	}
	if kind == originGitLab {
		message = clip(glSafeCommit(message), 500)
		if _, err := run(ctx, wt, sd, 20*time.Second, "git", "diff", "--cached", "--quiet"); err == nil {
			if subj, err := run(ctx, wt, sd, 10*time.Second, "git", "log", "-1", "--format=%B"); err == nil && strings.TrimSpace(subj) == strings.TrimSpace(message) {
				return nil // HEAD already holds exactly this commit (a retried publish)
			}
		}
	}
	// Nothing staged (the files equal HEAD): report it plainly instead of git's "nothing added to
	// commit but untracked files present", which callers would not recognise.
	if _, err := run(ctx, wt, sd, 20*time.Second, "git", "diff", "--cached", "--quiet"); err == nil {
		return ErrNothingToCommit
	}
	_, err = run(ctx, wt, sd, 30*time.Second, "git",
		"-c", "core.hooksPath=/dev/null", "-c", "user.name=qa-automation", "-c", "user.email=qa-automation@mfardiansyah.id",
		"commit", "--no-verify", "-m", message)
	return err
}

// syncWithOrigin fetches origin/<branch> (the pull request's branch) and, when it holds commits the
// worktree does not, rebases the worktree's commits onto it, so the push is a fast-forward. A branch
// not on origin yet (the first push) or a failed fetch leaves the worktree as it is; a rebase
// conflict is aborted and returned.
func syncWithOrigin(ctx context.Context, wt, branch string) error {
	sd := []string{wt}
	// Refresh only this branch's remote-tracking ref.
	if _, err := run(ctx, wt, sd, 90*time.Second, "git", "fetch", "origin",
		"+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return nil // not on origin yet, or no read access: the push reports any real problem
	}
	remote := "refs/remotes/origin/" + branch
	// The worktree already contains everything on origin: a plain fast-forward push.
	if _, err := run(ctx, wt, sd, 10*time.Second, "git", "merge-base", "--is-ancestor", remote, "HEAD"); err == nil {
		return nil
	}
	// Someone pushed to the pull request: replay the job's commits on top of it (hooks off).
	if _, err := run(ctx, wt, sd, 60*time.Second, "git",
		"-c", "core.hooksPath=/dev/null", "-c", "user.name=qa-automation", "-c", "user.email=qa-automation@mfardiansyah.id",
		"rebase", remote); err != nil {
		_, _ = run(ctx, wt, sd, 30*time.Second, "git", "rebase", "--abort")
		return fmt.Errorf("origin/%s has commits that conflict with the job's commits: %w", branch, err)
	}
	return nil
}

// RebaseOnBase replays the job branch's commits onto the latest origin/<base> and force-pushes the
// branch with a lease, so a pull request is marked ready only on top of the current base
// (CASE_AUTO_PR.md §3.3). It first takes in what others pushed to the pull request's branch
// (syncWithOrigin). It reports whether it rewrote and pushed the branch: false when origin/<base>
// is already in HEAD. A rebase conflict is aborted and returned (ErrRebaseConflict), leaving the branch
// as it was.
// GitHub and local origins only: on GitLab it does nothing (false, nil). WRITE-CLASS: the caller
// must have passed repoWriteAllowed(RepoOpPush).
func (p *Pool) RebaseOnBase(ctx context.Context, wt, branch, base string) (bool, error) {
	// Validate the job branch (qa-auto/...) and the base branch name before running git.
	if err := validAutoBranch(branch); err != nil {
		return false, err
	}
	if err := ValidateBranch(base); err != nil {
		return false, err
	}
	// The worktree must be one of the pool's own worktrees.
	if err := p.checkWorktree(wt); err != nil {
		return false, err
	}
	// Only GitHub and local origins are rebased; GitLab pushes need the write-token path.
	kind, host, err := originKindOf(wt)
	if err != nil {
		return false, wrapHost(err, host, branch, 0)
	}
	switch kind {
	case originRefused:
		return false, ErrNotGitHub
	case originGitLab:
		return false, nil
	}
	sd := []string{wt}
	// A crash can leave a rebase in progress: git would refuse to start another one.
	if err := abortLeftoverRebase(ctx, wt); err != nil {
		return false, err
	}
	// Take in commits others pushed to the pull request's branch, so the lease below holds.
	if err := syncWithOrigin(ctx, wt, branch); err != nil {
		return false, err
	}
	// Refresh origin/<base>: the rebase target.
	if _, err := run(ctx, wt, sd, 90*time.Second, "git", "fetch", "origin",
		"+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		return false, fmt.Errorf("fetching origin/%s failed: %w", base, err)
	}
	target := "refs/remotes/origin/" + base
	// HEAD already contains origin/<base>: nothing to rewrite.
	if _, err := run(ctx, wt, sd, 10*time.Second, "git", "merge-base", "--is-ancestor", target, "HEAD"); err == nil {
		return false, nil
	}
	// The branch's tip on origin, used as the lease: the force-push fails if it moved meanwhile.
	lease, _ := run(ctx, wt, sd, 10*time.Second, "git", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch)
	lease = strings.TrimSpace(lease)
	// Replay the job's commits on the new base (hooks off, bot identity).
	if _, err := run(ctx, wt, sd, 60*time.Second, "git",
		"-c", "core.hooksPath=/dev/null", "-c", "user.name=qa-automation", "-c", "user.email=qa-automation@mfardiansyah.id",
		"rebase", target); err != nil {
		paths, _ := conflictPaths(ctx, wt)
		_, _ = run(ctx, wt, sd, 30*time.Second, "git", "rebase", "--abort")
		if len(paths) == 0 {
			return false, fmt.Errorf("the rebase onto origin/%s failed: %w", base, err)
		}
		return false, fmt.Errorf("%w (origin/%s) in %s: %w", ErrRebaseConflict, base, strings.Join(paths, ", "), err)
	}
	// Force-push only this branch, and only if origin still holds the tip we rebased from.
	args := []string{"push"}
	if lease != "" {
		args = append(args, "--force-with-lease=refs/heads/"+branch+":"+lease)
	}
	args = append(args, "origin", "refs/heads/"+branch+":refs/heads/"+branch)
	if _, err := run(ctx, wt, sd, 120*time.Second, "git", args...); err != nil {
		return false, fmt.Errorf("force-pushing %s after the rebase failed: %w", branch, err)
	}
	return true, nil
}

// Push pushes branch (qa-auto/...) to origin. WRITE-CLASS: the caller must have passed
// repoWriteAllowed(RepoOpPush). The refspec is explicit and never forced. GitHub and local origins
// only: a GitLab push needs the product repo URL (PushRepo).
func (p *Pool) Push(ctx context.Context, wt, branch string) error {
	return p.PushRepo(ctx, wt, branch, "")
}

// PushRepo is Push with the product repo URL (product_repos.repo_url). On a GitLab origin it pushes
// HEAD to fetchURL(repoURL) with the host's write token from a private git directory (runWrite);
// the worktree's origin is only a consistency guard (GITLAB_MERGE_REQUESTS.md G2, §3.3).
func (p *Pool) PushRepo(ctx context.Context, wt, branch, repoURL string) error {
	if err := validAutoBranch(branch); err != nil {
		return err
	}
	if err := p.checkWorktree(wt); err != nil {
		return err
	}
	kind, host, err := originKindOf(wt)
	if err != nil {
		return wrapHost(err, host, branch, 0)
	}
	if kind == originRefused {
		return ErrNotGitHub
	}
	// Bring in what the pull request's branch got on origin since the last push.
	if err := syncWithOrigin(ctx, wt, branch); err != nil {
		return err
	}
	switch kind {
	case originGitLab:
		if err := gitlabTargetMatches(wt, repoURL); err != nil {
			return wrapHost(err, host, branch, 0)
		}
		if os.Getenv(WriteTokenEnvName(host)) == "" {
			return wrapHost(ErrNoWriteToken, host, branch, 0)
		}
		if err := checkPushConfig(wt); err != nil {
			return wrapHost(err, host, branch, 0)
		}
		sha, err := p.HeadSHA(ctx, wt)
		if err != nil {
			return err
		}
		out, err := pushWrite(ctx, wt, host, fetchURL(repoURL), sha, branch)
		if err != nil {
			return pushRejection(out, err, host, branch)
		}
		return nil
	}
	if _, err = run(ctx, wt, []string{wt}, 120*time.Second, "git", "push", "origin", "refs/heads/"+branch+":refs/heads/"+branch); err != nil {
		return err
	}
	// Track the pushed branch (best effort): git status then compares with the pull request's
	// branch, not the default branch.
	_, _ = run(ctx, wt, []string{wt}, 10*time.Second, "git", "branch", "--set-upstream-to=origin/"+branch, branch)
	return nil
}

// pushWrite is runWrite; tests replace it to see the push target without a network.
var pushWrite = runWrite

// pushRejection maps a failed write-token push (LC_ALL=C output) to the §3.3 table, first match wins.
func pushRejection(out string, err error, host, branch string) error {
	switch {
	case strings.Contains(out, "[remote rejected]") && strings.Contains(out, "protected branch"):
		return wrapHost(ErrWriteTokenRejected, host, branch, 0)
	case strings.Contains(out, "! [rejected]"):
		return wrapHost(ErrBranchExists, host, branch, 0)
	case strings.Contains(out, "HTTP Basic: Access denied") || strings.Contains(out, "Authentication failed") || authStatusRe.MatchString(out):
		return wrapHost(ErrWriteTokenRejected, host, branch, 0)
	}
	return err
}

// OpenPR runs `gh pr create` for head into base and returns the pull request URL.
// WRITE-CLASS: the caller must have passed repoWriteAllowed(RepoOpOpenPR). GitHub origins only; a
// GitLab merge request needs the product repo URL (OpenPRRepo).
func (p *Pool) OpenPR(ctx context.Context, wt, base, head, title, body string) (string, error) {
	return p.OpenPRRepo(ctx, wt, base, head, title, body, "")
}

// OpenPRRepo is OpenPR with the product repo URL. On a GitLab origin it opens (or adopts) a merge
// request through the GitLab API (gitlab.go, GITLAB_MERGE_REQUESTS.md §4.2).
func (p *Pool) OpenPRRepo(ctx context.Context, wt, base, head, title, body, repoURL string) (string, error) {
	if err := validAutoBranch(head); err != nil {
		return "", err
	}
	if err := ValidateBranch(base); err != nil {
		return "", err
	}
	if err := p.checkWorktree(wt); err != nil {
		return "", err
	}
	if t := strings.TrimSpace(title); t == "" || len(t) > 250 {
		return "", inputErr("invalid PR title")
	}
	kind, host, err := originKindOf(wt)
	if err != nil {
		return "", wrapHost(err, host, head, 0)
	}
	switch kind {
	case originRefused:
		return "", ErrNotGitHub
	case originGitLab:
		if err := gitlabTargetMatches(wt, repoURL); err != nil {
			return "", wrapHost(err, host, head, 0)
		}
		sha, err := p.HeadSHA(ctx, wt)
		if err != nil {
			return "", err
		}
		return gl.openMR(ctx, repoURL, base, head, title, body, sha)
	}
	if strings.HasPrefix(strings.TrimSpace(title), "-") {
		return "", inputErr("invalid PR title")
	}
	out, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "pr", "create", "--base", base, "--head", head, "--title", title, "--body", body)
	if err != nil {
		return "", err
	}
	return ParsePRURL(out)
}

// OpenDraftPRRepo is OpenPRRepo for a pull request that is still being worked on
// (CASE_AUTO_PR.md): `gh pr create --draft` on GitHub, a "Draft: " title on GitLab (GitLab treats
// that prefix as a draft merge request). WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) OpenDraftPRRepo(ctx context.Context, wt, base, head, title, body, repoURL string) (string, error) {
	kind, host, err := originKindOf(wt)
	if err != nil {
		return "", wrapHost(err, host, head, 0)
	}
	if kind == originGitLab {
		return p.OpenPRRepo(ctx, wt, base, head, "Draft: "+title, body, repoURL)
	}
	if err := validAutoBranch(head); err != nil {
		return "", err
	}
	if err := ValidateBranch(base); err != nil {
		return "", err
	}
	if err := p.checkWorktree(wt); err != nil {
		return "", err
	}
	if t := strings.TrimSpace(title); t == "" || len(t) > 250 || strings.HasPrefix(t, "-") {
		return "", inputErr("invalid PR title")
	}
	if kind == originRefused {
		return "", ErrNotGitHub
	}
	out, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "pr", "create", "--draft", "--base", base, "--head", head, "--title", title, "--body", body)
	if err != nil {
		return "", err
	}
	return ParsePRURL(out)
}

// prTarget checks a GitHub pull request URL and the worktree it is acted on from.
func (p *Pool) prTarget(wt, prURL string) error {
	if err := p.checkWorktree(wt); err != nil {
		return err
	}
	if prURLRe.FindString(prURL) != prURL {
		return inputErr("invalid pull request URL")
	}
	kind, host, err := originKindOf(wt)
	if err != nil {
		return wrapHost(err, host, "", 0)
	}
	if kind != originGitHub {
		return ErrNotGitHub
	}
	return nil
}

// ReadyPR sets the final title and body of a draft pull request and marks it ready for review
// (CASE_AUTO_PR.md). GitHub only. WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) ReadyPR(ctx context.Context, wt, prURL, title, body string) error {
	if err := p.prTarget(wt, prURL); err != nil {
		return err
	}
	if t := strings.TrimSpace(title); t == "" || len(t) > 250 || strings.HasPrefix(t, "-") {
		return inputErr("invalid PR title")
	}
	// CASE_AUTO_PR.md §3.2: ready first, then the title and body, so a failure never leaves a
	// ready-looking title on a draft. `gh pr ready` exits 0 on a pull request that is ready already.
	if _, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "pr", "ready", prURL); err != nil {
		return err
	}
	if err := p.editPR(ctx, wt, prURL, title, &body); err != nil {
		return fmt.Errorf("%w: %v", ErrEditAfterReady, err)
	}
	return nil
}

// ErrEditAfterReady: ReadyPR marked the pull request ready, then could not set its title and body.
var ErrEditAfterReady = errors.New("the pull request is ready but its title and body were not updated")

// ReadyLabelColor and ReadyLabelDescription describe the label LabelPR creates (CASE_AUTO_PR.md §3.2).
const (
	ReadyLabelColor       = "0E8A16"
	ReadyLabelDescription = "QA tool: test case automated, PR ready"
)

// EnsureLabel creates label in the pull request's repository when it is missing (`gh label create
// --force`, idempotent and safe when two jobs race; gh's output is not parsed). Add it with LabelPR.
// GitHub only. WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) EnsureLabel(ctx context.Context, wt, prURL, label string) error {
	if err := p.prTarget(wt, prURL); err != nil {
		return err
	}
	if !labelRe.MatchString(label) {
		return inputErr("invalid label")
	}
	_, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "label", "create", label, "--color", ReadyLabelColor, "--description", ReadyLabelDescription, "--force")
	return err
}

// UnlabelPR removes label from the pull request. GitHub only. WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) UnlabelPR(ctx context.Context, wt, prURL, label string) error {
	if err := p.prTarget(wt, prURL); err != nil {
		return err
	}
	if !labelRe.MatchString(label) {
		return inputErr("invalid label")
	}
	return p.removeLabel(ctx, wt, prURL, label)
}

// DraftPR turns a pull request back into a draft (`gh pr ready --undo`) and sets its title: a job
// that continues an earlier job's pull request clears that job's ready signal (CASE_AUTO_PR.md §3.2).
// GitHub only. WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) DraftPR(ctx context.Context, wt, prURL, title string) error {
	if err := p.prTarget(wt, prURL); err != nil {
		return err
	}
	if t := strings.TrimSpace(title); t == "" || len(t) > 250 || strings.HasPrefix(t, "-") {
		return inputErr("invalid PR title")
	}
	if _, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "pr", "ready", "--undo", prURL); err != nil {
		return err
	}
	return p.editPR(ctx, wt, prURL, title, nil)
}

// CommentPR adds a comment to a pull request (a failed job's reason on its draft). GitHub only.
// WRITE-CLASS: repoWriteAllowed(RepoOpOpenPR).
func (p *Pool) CommentPR(ctx context.Context, wt, prURL, body string) error {
	if err := p.prTarget(wt, prURL); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return inputErr("empty comment")
	}
	_, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", "pr", "comment", prURL, "--body", body)
	return err
}

// ParsePRURL finds the pull request URL in gh's output (it prints the URL last).
func ParsePRURL(out string) (string, error) {
	all := prURLRe.FindAllString(out, -1)
	if len(all) == 0 {
		return "", fmt.Errorf("gh did not print a pull request URL")
	}
	return all[len(all)-1], nil
}

// RemoteHead returns the commit SHA of origin/<branch> in the clone at rootDir (after FetchOrigin).
func (p *Pool) RemoteHead(ctx context.Context, rootDir, branch string) (string, error) {
	if err := ValidateBranch(branch); err != nil {
		return "", err
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return "", err
	}
	if !isGitRepo(abs) {
		return "", inputErr("the repo is not cloned yet")
	}
	out, err := run(ctx, abs, []string{abs}, 10*time.Second, "git", "rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if !shaHexRe.MatchString(sha) {
		return "", fmt.Errorf("git rev-parse: unexpected output")
	}
	return sha, nil
}

// RemoveWorktree deletes the worktree of an automation branch and its local branch (a finished or
// failed job cleaning up). Both are ours by the qa-auto/ prefix; the remote branch is not touched.
// Missing pieces are not an error.
func (p *Pool) RemoveWorktree(ctx context.Context, rootDir, branch string) error {
	if err := validAutoBranch(branch); err != nil {
		return err
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return err
	}
	wt, err := p.ResolveWorktreeDir(rootDir, Slug(branch))
	if err != nil {
		return err
	}
	unlock, err := p.lockWait(ctx, abs, 2*time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	if !isGitRepo(abs) {
		return nil
	}
	sd := []string{abs, wt}
	if _, err := os.Lstat(wt); err == nil {
		if _, err := run(ctx, abs, sd, 30*time.Second, "git", "worktree", "remove", "--force", wt); err != nil {
			return err
		}
	}
	_, _ = run(ctx, abs, sd, 20*time.Second, "git", "worktree", "prune")
	if _, err := run(ctx, abs, sd, 10*time.Second, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if _, err := run(ctx, abs, sd, 20*time.Second, "git", "branch", "-D", branch); err != nil {
			return err
		}
	}
	return nil
}

// ---- Reading git config without exec (GITLAB_MERGE_REQUESTS.md §3.2) ----

// ErrNoOrigin and ErrOriginUnsafe are the origin errors of the GitLab path (§3.2, §5.1).
var (
	ErrNoOrigin     = errors.New("the worktree has no origin remote")
	ErrOriginUnsafe = errors.New("the worktree's git config is not safe for a write-token push")
)

type originKind int

const (
	originGitHub originKind = iota
	originLocal
	originGitLab
	originRefused
)

type gitConfigEntry struct{ section, subsection, key, value string } // section and key lower-cased
type gitConfig struct{ entries []gitConfigEntry }

var (
	cfgSectionRe = regexp.MustCompile(`^\[([A-Za-z0-9.-]+)\]$`)
	cfgSubRe     = regexp.MustCompile(`^\[([A-Za-z0-9.-]+)\s+"((?:[^"\\]|\\["\\])*)"\]$`)
	cfgKeyRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
)

// gitDirs returns the git directory and the common directory of the worktree at wt.
func gitDirs(wt string) (gitDir, common string, err error) {
	dotGit := filepath.Join(wt, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return "", "", ErrNoOrigin
	}
	gitDir = dotGit
	if !fi.IsDir() {
		b, ok := readRegular(dotGit)
		if !ok {
			return "", "", ErrOriginUnsafe
		}
		line := strings.TrimSpace(string(b))
		p, found := strings.CutPrefix(line, "gitdir:")
		if !found || strings.Contains(line, "\n") {
			return "", "", ErrOriginUnsafe
		}
		p = strings.TrimSpace(p)
		if !filepath.IsAbs(p) {
			p = filepath.Join(wt, p)
		}
		gitDir = filepath.Clean(p)
	}
	common = gitDir
	if b, ok := readRegular(filepath.Join(gitDir, "commondir")); ok {
		c := strings.TrimSpace(string(b))
		if c == "" || strings.Contains(c, "\n") {
			return "", "", ErrOriginUnsafe
		}
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitDir, c)
		}
		common = filepath.Clean(c)
	}
	return gitDir, common, nil
}

// parseGitConfig parses one config file with the §3.2 grammar. Anything outside it is an error.
func parseGitConfig(b []byte) (*gitConfig, error) {
	cfg := &gitConfig{}
	section, sub, inSection := "", "", false
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasSuffix(line, `\`) {
			return nil, ErrOriginUnsafe // continuation lines are not supported
		}
		if line[0] == '[' {
			if m := cfgSectionRe.FindStringSubmatch(line); m != nil {
				section, sub, inSection = strings.ToLower(m[1]), "", true
				continue
			}
			if m := cfgSubRe.FindStringSubmatch(line); m != nil {
				section, sub, inSection = strings.ToLower(m[1]), strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2]), true
				continue
			}
			return nil, ErrOriginUnsafe
		}
		if !inSection {
			return nil, ErrOriginUnsafe
		}
		key, val, hasEq := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !cfgKeyRe.MatchString(key) {
			return nil, ErrOriginUnsafe
		}
		v := "true"
		if hasEq {
			var err error
			if v, err = parseCfgValue(strings.TrimSpace(val)); err != nil {
				return nil, err
			}
		}
		cfg.entries = append(cfg.entries, gitConfigEntry{section: section, subsection: sub, key: strings.ToLower(key), value: v})
	}
	return cfg, nil
}

// parseCfgValue unquotes a value: double quotes removed, only \" \\ \n \t escapes inside them,
// and # or ; outside quotes starting an inline comment.
func parseCfgValue(v string) (string, error) {
	var out strings.Builder
	inQ := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '"':
			inQ = !inQ
		case c == '\\':
			if i+1 >= len(v) {
				return "", ErrOriginUnsafe
			}
			i++
			switch v[i] {
			case '"', '\\':
				out.WriteByte(v[i])
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			default:
				return "", ErrOriginUnsafe
			}
		case !inQ && (c == '#' || c == ';'):
			return strings.TrimSpace(out.String()), nil
		default:
			out.WriteByte(c)
		}
	}
	if inQ {
		return "", ErrOriginUnsafe
	}
	return strings.TrimSpace(out.String()), nil
}

// readWorktreeConfig reads the shared config (<commondir>/config) and, when present, the
// per-worktree config (<gitdir>/config.worktree), through readRegular.
func readWorktreeConfig(wt string) (shared, perWorktree *gitConfig, err error) {
	gitDir, common, err := gitDirs(wt)
	if err != nil {
		return nil, nil, err
	}
	b, ok := readRegular(filepath.Join(common, "config"))
	if !ok {
		return nil, nil, ErrNoOrigin
	}
	if shared, err = parseGitConfig(b); err != nil {
		return nil, nil, err
	}
	perWorktree = &gitConfig{}
	if _, statErr := os.Lstat(filepath.Join(gitDir, "config.worktree")); statErr == nil {
		b, ok := readRegular(filepath.Join(gitDir, "config.worktree"))
		if !ok {
			return nil, nil, ErrOriginUnsafe
		}
		if perWorktree, err = parseGitConfig(b); err != nil {
			return nil, nil, err
		}
	}
	return shared, perWorktree, nil
}

// originURL returns the url of the single [remote "origin"] section of the shared config.
func originURL(wt string) (string, error) {
	shared, _, err := readWorktreeConfig(wt)
	if err != nil {
		return "", err
	}
	return originOf(shared)
}

func originOf(cfg *gitConfig) (string, error) {
	sections := map[int]bool{}
	urls := []string{}
	prev := -1
	idx := 0
	for i, e := range cfg.entries {
		if e.section == "remote" && e.subsection == "origin" {
			if prev != i-1 {
				idx++
			}
			sections[idx] = true
			prev = i
			if e.key == "url" {
				urls = append(urls, e.value)
			}
		}
	}
	switch {
	case len(urls) > 1:
		return "", ErrOriginUnsafe
	case len(urls) == 0:
		return "", ErrNoOrigin
	}
	return urls[0], nil
}

// originKind decides the path of Push, OpenPR and Commit (§3.2 table; fail closed).
func originKindOf(wt string) (kind originKind, host string, err error) {
	shared, _, err := readWorktreeConfig(wt)
	if err != nil {
		return originRefused, "", err
	}
	if n := countOriginSections(shared); n > 1 {
		return originRefused, "", ErrOriginUnsafe
	}
	u, err := originOf(shared)
	if err != nil {
		return originRefused, "", err
	}
	switch {
	case IsGitHub(u):
		return originGitHub, "", nil
	case !remoteOffGitHub(u):
		return originLocal, "", nil
	}
	if h, _, ok := parseHostURL(u); ok {
		return originGitLab, h, nil
	}
	return originRefused, "", nil
}

// countOriginSections counts [remote "origin"] headers (entries of separate sections).
func countOriginSections(cfg *gitConfig) int {
	n := 0
	in := false
	for _, e := range cfg.entries {
		cur := e.section == "remote" && e.subsection == "origin"
		if cur && !in {
			n++
		}
		in = cur
	}
	return n
}

// allowedPushKey is the §3.2 allow-list for a write-token push (defence in depth: the push itself
// never reads this config, §3.3).
func allowedPushKey(e gitConfigEntry) bool {
	switch e.section {
	case "core":
		switch e.key {
		case "repositoryformatversion", "filemode", "bare", "logallrefupdates", "ignorecase", "precomposeunicode", "symlinks":
			return true
		}
	case "remote":
		if e.subsection != "origin" {
			return false
		}
		switch e.key {
		case "url", "fetch":
			return true
		case "pushurl":
			return e.value == "DISABLED" // SetPushPolicy's own marker
		}
	case "branch":
		switch e.key {
		case "remote", "merge", "rebase":
			return true
		}
	case "extensions":
		return e.key == "worktreeconfig"
	}
	return false
}

// checkPushConfig refuses with ErrOriginUnsafe unless every entry of the shared config and of
// config.worktree is on the allow-list, and the origin is single.
func checkPushConfig(wt string) error {
	shared, per, err := readWorktreeConfig(wt)
	if err != nil {
		return err
	}
	if countOriginSections(shared) > 1 || countOriginSections(per) > 0 {
		return ErrOriginUnsafe
	}
	if _, err := originOf(shared); err != nil {
		return err
	}
	for _, c := range []*gitConfig{shared, per} {
		for _, e := range c.entries {
			if !allowedPushKey(e) {
				return ErrOriginUnsafe
			}
		}
	}
	return nil
}

// gitlabTargetMatches checks that repoURL parses on an allowed host (before fetchURL, which falls
// back to GitHub) and names the same host and path as the worktree's origin, case-insensitively.
func gitlabTargetMatches(wt, repoURL string) error {
	rh, rsegs, ok := parseHostURL(strings.TrimSpace(repoURL))
	if !ok {
		return ErrOriginUnsafe
	}
	o, err := originURL(wt)
	if err != nil {
		return err
	}
	oh, osegs, ok := parseHostURL(o)
	if !ok || !strings.EqualFold(oh, rh) || !strings.EqualFold(strings.Join(osegs, "/"), strings.Join(rsegs, "/")) {
		return ErrOriginUnsafe
	}
	return nil
}
