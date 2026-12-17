//go:build linux

package repopool

// LinkPrivateFilesSub gives a case-automation worktree the clone's private files (the
// credentials.json an Admin keeps from the dashboard). A worktree is a fresh checkout, and
// test-data/private is git-ignored, so without this every role guard of a generated spec reads
// "not configured" even though the clone holds the account.

import (
	"os"
	"path/filepath"
)

// LinkPrivateFilesSub points <wt>/<subDir>/test-data/private/<name> at the clone's file of the
// same name with a relative symlink (valid on the host and in the backend container), for every
// git-ignored private file of the clone. Tracked templates (README.md, *.example.json) are skipped:
// the worktree already has its own copy. An existing entry in the worktree is never replaced. It
// answers how many files were linked; a clone without a private directory links nothing.
func (p *Pool) LinkPrivateFilesSub(rootDir, subDir, wt string) (int, error) {
	// Validate the monorepo sub directory the same way node_modules linking does.
	if err := ValidateSubDir(subDir); err != nil {
		return 0, err
	}
	// Resolve the clone root, confined to the pool root.
	abs, err := p.ResolveDir(rootDir)
	if err != nil {
		return 0, err
	}
	// Refuse a worktree outside the pool or one that is not a plain directory.
	if err := p.checkWorktree(wt); err != nil {
		return 0, err
	}
	// The clone's automation project and its private files (O_NOFOLLOW listing, valid names only).
	srcProj := filepath.Join(abs, filepath.FromSlash(subDir))
	files, err := p.ListPrivate(srcProj)
	if err != nil {
		return 0, nil // no private directory in the clone: nothing to link
	}
	// The worktree's private directory must exist as a real directory (it holds the tracked templates).
	dstDir := filepath.Join(wt, filepath.FromSlash(subDir), filepath.FromSlash(PrivateDir))
	if fi, err := os.Lstat(dstDir); err != nil || !fi.IsDir() {
		return 0, nil // the branch has no private directory
	}
	// Relative path from the worktree's private directory to the clone's.
	srcDir := filepath.Join(srcProj, filepath.FromSlash(PrivateDir))
	rel, err := filepath.Rel(dstDir, srcDir)
	if err != nil {
		return 0, err
	}
	linked := 0
	for _, f := range files {
		// Templates are tracked and already present in the worktree.
		if f.ReadOnly {
			continue
		}
		dst := filepath.Join(dstDir, f.Name)
		// Never overwrite what the worktree already has.
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := os.Symlink(filepath.Join(rel, f.Name), dst); err != nil {
			return linked, err
		}
		linked++
	}
	return linked, nil
}
