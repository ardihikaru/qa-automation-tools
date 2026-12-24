package repopool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A sync during a job must not delete the job's worktree, which is clean between its commits; the
// worktree of a job that ended long ago is still tidied up.
func TestSyncKeepsRecentAutomationWorktree(t *testing.T) {
	e := newItEnv(t)
	branch := "qa-auto/tc-a-001-20261224225606"
	wt, err := e.pool.AddWorktree(context.Background(), "o/r", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if res := e.sync(t, true, BranchSpec{"main", true}); res[branch].Status != "" {
		t.Fatalf("sync touched the job's branch: %+v", res[branch])
	}
	if _, err := os.Stat(filepath.Join(wt, "README")); err != nil {
		t.Fatalf("the job's worktree is gone: %v", err)
	}

	log := strings.TrimSpace(git(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD"))
	old := time.Now().Add(-AutoWorktreeKeep - time.Hour)
	if err := os.Chtimes(log, old, old); err != nil {
		t.Fatal(err)
	}
	if res := e.sync(t, true, BranchSpec{"main", true}); res[branch].Message != "worktree removed" {
		t.Fatalf("old worktree: %+v", res[branch])
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("old worktree still there: %v", err)
	}
}
