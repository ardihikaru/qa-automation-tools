package repopool

// Pinned read-only worktrees of the case automation v2 (CASE_AUTOMATION_AGENT.md §4): for every
// manifest repo other than the automation repo, a detached worktree at one commit, next to the
// repo's clone (<rootDir>.branches/qa-auto--<code>--ro-<key>). Reads never touch the clone's main
// checkout, so a concurrent FetchOrigin cannot change them. The worktree is locked (`git worktree
// add --lock`), so SyncBranches, which removes unlisted clean worktrees without --force, keeps it;
// RemoveReadOnlyWorktree removes it with a double --force.
//
// ShowFile and HasFile read one file of a commit (`git show <ref>:<path>`) without a checkout.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ReadOnlySlugPrefix starts the slug of every read-only worktree (a qa-auto/ branch slug).
const ReadOnlySlugPrefix = "qa-auto--"

var (
	roSlugRe   = regexp.MustCompile(`^qa-auto--[a-z0-9-]{1,40}--ro-[a-z0-9_-]{1,32}$`)
	gitPathRe  = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._/-]*$`)
	gitRefRe   = regexp.MustCompile(`^(?:[0-9a-f]{40}|refs/remotes/origin/[A-Za-z0-9._/-]+|origin/[A-Za-z0-9._/-]+)$`)
	errBadPath = inputErr("invalid repo path")
)

// ReadOnlySlug is the worktree slug of a read-only checkout of manifest repo key for a case.
func ReadOnlySlug(code, key string) string {
	return ReadOnlySlugPrefix + strings.ToLower(code) + "--ro-" + strings.ToLower(key)
}

// AddReadOnlyWorktree creates (or re-creates) the detached, locked worktree slug of the clone at
// rootDir at sha, or at the current commit of origin/<branch> when sha is "". It returns the
// worktree's absolute path and the commit it holds. A leftover worktree of the same slug is
// removed first.
func (p *Pool) AddReadOnlyWorktree(ctx context.Context, rootDir, slug, branch, sha string) (string, string, error) {
	if !roSlugRe.MatchString(slug) {
		return "", "", inputErr("not a read-only worktree slug")
	}
	if sha != "" && !shaHexRe.MatchString(sha) {
		return "", "", inputErr("invalid commit")
	}
	if sha == "" {
		if err := ValidateBranch(branch); err != nil {
			return "", "", err
		}
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return "", "", err
	}
	wt, err := p.ResolveWorktreeDir(rootDir, slug)
	if err != nil {
		return "", "", err
	}
	unlock, err := p.lockWait(ctx, abs, 2*time.Minute)
	if err != nil {
		return "", "", err
	}
	defer unlock()
	if !isGitRepo(abs) {
		return "", "", inputErr("the repo is not cloned yet")
	}
	sd := []string{abs, wt}
	if sha == "" {
		out, err := run(ctx, abs, sd, 10*time.Second, "git", "rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
		if err != nil {
			return "", "", inputErr("branch " + branch + " not found on origin")
		}
		sha = strings.TrimSpace(out)
		if !shaHexRe.MatchString(sha) {
			return "", "", errors.New("git rev-parse: unexpected output")
		}
	} else if _, err := run(ctx, abs, sd, 10*time.Second, "git", "cat-file", "-e", sha+"^{commit}"); err != nil {
		return "", "", inputErr("commit " + sha[:12] + " is not in the clone")
	}
	if _, err := os.Lstat(wt); err == nil {
		if _, err := run(ctx, abs, sd, 30*time.Second, "git", "worktree", "remove", "--force", "--force", wt); err != nil {
			return "", "", err
		}
	}
	_, _ = run(ctx, abs, sd, 20*time.Second, "git", "worktree", "prune")
	if _, err := run(ctx, abs, sd, 60*time.Second, "git", "worktree", "add", "--detach", "--lock", wt, sha); err != nil {
		return "", "", err
	}
	p.FixOwner(filepath.Dir(wt))
	return wt, sha, nil
}

// RemoveReadOnlyWorktree removes the read-only worktree slug of the clone at rootDir. A missing
// worktree is not an error.
func (p *Pool) RemoveReadOnlyWorktree(ctx context.Context, rootDir, slug string) error {
	if !roSlugRe.MatchString(slug) {
		return inputErr("not a read-only worktree slug")
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return err
	}
	wt, err := p.ResolveWorktreeDir(rootDir, slug)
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
		if _, err := run(ctx, abs, sd, 30*time.Second, "git", "worktree", "remove", "--force", "--force", wt); err != nil {
			return err
		}
	}
	_, _ = run(ctx, abs, sd, 20*time.Second, "git", "worktree", "prune")
	return nil
}

// ShowFile returns the content of path (repo-relative) at ref in the clone at rootDir, at most
// maxBytes. ref is a full commit id, "origin/<branch>" or "refs/remotes/origin/<branch>".
func (p *Pool) ShowFile(ctx context.Context, rootDir, ref, path string, maxBytes int64) ([]byte, error) {
	abs, err := p.showArgs(rootDir, ref, path)
	if err != nil {
		return nil, err
	}
	return runBytes(ctx, abs, []string{abs}, nil, nil, 20*time.Second, maxBytes, "git", "show", ref+":"+path)
}

// HasFile reports whether path exists as a file at ref in the clone at rootDir. Any git failure
// (unknown ref, missing path) is false.
func (p *Pool) HasFile(ctx context.Context, rootDir, ref, path string) bool {
	abs, err := p.showArgs(rootDir, ref, path)
	if err != nil {
		return false
	}
	out, err := run(ctx, abs, []string{abs}, 10*time.Second, "git", "cat-file", "-t", ref+":"+path)
	return err == nil && strings.TrimSpace(out) == "blob"
}

func (p *Pool) showArgs(rootDir, ref, path string) (string, error) {
	if !gitRefRe.MatchString(ref) || strings.Contains(ref, "..") {
		return "", inputErr("invalid ref")
	}
	if len(path) > 300 || !gitPathRe.MatchString(path) || strings.Contains(path, "..") || strings.Contains(path, "//") {
		return "", errBadPath
	}
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return "", err
	}
	if !isGitRepo(abs) {
		return "", inputErr("the repo is not cloned yet")
	}
	return abs, nil
}
