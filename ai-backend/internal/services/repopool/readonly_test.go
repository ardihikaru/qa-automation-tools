package repopool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnlyWorktreeLifecycle(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	slug := ReadOnlySlug("TC-AB-001", "frontend")
	if slug != "qa-auto--tc-ab-001--ro-frontend" {
		t.Fatal(slug)
	}
	wt, sha, err := p.AddReadOnlyWorktree(ctx, "auto", slug, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(sha) != 40 {
		t.Fatalf("sha %q", sha)
	}
	if b, err := os.ReadFile(filepath.Join(wt, "AGENTS.md")); err != nil || string(b) != "hi" {
		t.Fatalf("content %q %v", b, err)
	}
	// Detached and locked: a plain `git worktree remove` (what SyncBranches runs) refuses it.
	if out := wtGit(t, filepath.Join(root, "auto"), "worktree", "list", "--porcelain"); !strings.Contains(out, "detached") || !strings.Contains(out, "locked") {
		t.Fatalf("worktree list:\n%s", out)
	}
	// Re-created at the recorded SHA (resume).
	wt2, sha2, err := p.AddReadOnlyWorktree(ctx, "auto", slug, "", sha)
	if err != nil || sha2 != sha || wt2 != wt {
		t.Fatalf("re-create: %s %s %v", wt2, sha2, err)
	}
	// ShowFile / HasFile at a ref.
	if b, err := p.ShowFile(ctx, "auto", "origin/main", "AGENTS.md", 1<<20); err != nil || string(b) != "hi" {
		t.Fatalf("show %q %v", b, err)
	}
	if !p.HasFile(ctx, "auto", "origin/main", "AGENTS.md") || p.HasFile(ctx, "auto", "origin/main", ".qa-tool/case-agent.json") {
		t.Fatal("HasFile")
	}
	if p.HasFile(ctx, "auto", "origin/main;rm", "AGENTS.md") || p.HasFile(ctx, "auto", "origin/main", "../x") {
		t.Fatal("HasFile accepted a bad ref or path")
	}
	if err := p.RemoveReadOnlyWorktree(ctx, "auto", slug); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	if err := p.RemoveReadOnlyWorktree(ctx, "auto", slug); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if _, _, err := p.AddReadOnlyWorktree(ctx, "auto", "qa-auto--x", "main", ""); err == nil {
		t.Fatal("bad slug accepted")
	}
	if _, _, err := p.AddReadOnlyWorktree(ctx, "auto", slug, "", "abc"); err == nil {
		t.Fatal("bad sha accepted")
	}
}
