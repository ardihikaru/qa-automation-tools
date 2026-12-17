//go:build linux

package repopool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestLinkPrivateFilesSub checks that a pool worktree gets relative links to the clone's
// git-ignored private files, never to the tracked templates, and never replaces an existing file.
func TestLinkPrivateFilesSub(t *testing.T) {
	p, repo := privateClone(t)
	ctx := context.Background()
	// The Admin's credentials file lives only in the clone (git-ignored).
	if _, err := p.WritePrivate(ctx, repo, "credentials.json", []byte(`[{"role":"ward-nurse"}]`)); err != nil {
		t.Fatal(err)
	}
	// A pool worktree of the clone: <root>/auto.branches/qa-auto--x.
	wt := filepath.Join(filepath.Dir(repo), "auto"+BranchesSuffix, "qa-auto--x")
	cmd := exec.Command("git", "worktree", "add", "-q", "-b", "qa-auto/x", wt)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v %s", err, out)
	}
	// Before linking the worktree has only the tracked templates.
	dst := filepath.Join(wt, "test-data", "private", "credentials.json")
	if _, err := os.Lstat(dst); err == nil {
		t.Fatal("credentials.json must not be in a fresh worktree")
	}
	n, err := p.LinkPrivateFilesSub("auto", "", wt)
	if err != nil || n != 1 {
		t.Fatalf("link: n=%d err=%v", n, err)
	}
	// The link is relative and resolves to the clone's content.
	target, _ := os.Readlink(dst)
	if filepath.IsAbs(target) {
		t.Fatalf("link must be relative: %s", target)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != `[{"role":"ward-nurse"}]` {
		t.Fatalf("read through link: %q %v", b, err)
	}
	// Templates stay the worktree's own tracked files.
	if fi, err := os.Lstat(filepath.Join(wt, "test-data", "private", "credentials.example.json")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("template must stay a regular file: %v", err)
	}
	// A second call links nothing: existing entries are kept.
	if n, err := p.LinkPrivateFilesSub("auto", "", wt); err != nil || n != 0 {
		t.Fatalf("relink: n=%d err=%v", n, err)
	}
	// A path outside the pool's worktrees is refused.
	if _, err := p.LinkPrivateFilesSub("auto", "", repo); err == nil {
		t.Fatal("the clone itself is not a worktree")
	}
}
