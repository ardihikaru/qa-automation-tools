package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/knowledge"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// fakeCatalogGit is fakeGit plus the merge: a merge makes the worktree's files the new default branch.
type fakeCatalogGit struct {
	*fakeGit
	mu       sync.Mutex
	merged   map[string][]byte
	mergeErr error
}

const editHeadSHA = "c0ffee0000000000000000000000000000000001"
const mergedSHA = "beef000000000000000000000000000000000002"

func (g *fakeCatalogGit) OpenPR(_ context.Context, _, base, head, title, body string) (string, error) {
	g.rec("pr " + base + " <- " + head)
	if !strings.Contains(body, "| status | DEV-DONE | PROD |") {
		return "", fmt.Errorf("the PR body lacks the change: %q", body)
	}
	return "https://github.com/o/auto-test/pull/9", nil
}
func (g *fakeCatalogGit) HeadSHA(context.Context, string) (string, error) { return editHeadSHA, nil }
func (g *fakeCatalogGit) MergePR(_ context.Context, _, url, sha string) error {
	g.rec("merge " + url + " " + sha)
	if g.mergeErr != nil {
		return g.mergeErr
	}
	files := map[string][]byte{}
	for rel := range g.tree {
		b, err := os.ReadFile(filepath.Join(g.wt, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		files[rel] = b
	}
	g.mu.Lock()
	g.merged = files
	g.mu.Unlock()
	g.fakeGit.mu.Lock()
	g.head = mergedSHA
	g.fakeGit.mu.Unlock()
	return nil
}
func (g *fakeCatalogGit) PRStatus(context.Context, string, string) (repopool.PRState, error) {
	return repopool.PRState{State: "MERGED", MergeCommit: mergedSHA}, nil
}

func newCatalogFix(t *testing.T) (*pubFix, *fakeCatalogGit) {
	t.Helper()
	f := newPubFix(t)
	g := &fakeCatalogGit{fakeGit: f.git}
	golden := loadGolden(t)
	f.sy.ReadTree = func(context.Context, int, string, string, func(string) bool, int64) (string, map[string][]byte, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.merged != nil {
			return mergedSHA, g.merged, nil
		}
		return goldenSHA, golden, nil
	}
	f.r.pubGit = g
	return f, g
}

func TestCatalogEditStatusJob(t *testing.T) {
	f, g := newCatalogFix(t)
	base := f.base() + "/catalog/edits"
	body := map[string]any{"kind": "feature_status", "code": "A01.03", "feature": map[string]any{"status": "PROD"}}

	kcall(t, f.r, "Viewer", http.MethodPost, base, body, http.StatusForbidden)
	kcall(t, f.r, "QA", http.MethodPost, base, map[string]any{"kind": "feature_status", "code": "A01.03", "feature": map[string]any{"status": "DONE"}}, http.StatusBadRequest)
	kcall(t, f.r, "QA", http.MethodPost, base, map[string]any{"kind": "nope"}, http.StatusBadRequest)
	if g.has("fetch") {
		t.Fatal("a refused request touched git")
	}
	out := kcall(t, f.r, "QA", http.MethodPost, base, body, http.StatusAccepted)
	id, _ := out["job_id"].(string)
	if st := f.waitJob(t, id); st != "completed" {
		var msg string
		_ = f.r.db.QueryRow(context.Background(), `SELECT COALESCE(error, '') FROM job_runs WHERE id = ?`, id).Scan(&msg)
		t.Fatalf("job %s: %s (calls %v)", st, msg, g.calls)
	}
	want := []string{"fetch", "head", "worktree qa-auto/kb-edit-a01-03-", "commit docs/modules/A-core.md", "push qa-auto/kb-edit-a01-03-", "pr main <- qa-auto/kb-edit-a01-03-", "remove",
		"merge https://github.com/o/auto-test/pull/9 " + editHeadSHA}
	if len(g.calls) != len(want) {
		t.Fatalf("git calls %v", g.calls)
	}
	for i, w := range want {
		if !strings.HasPrefix(g.calls[i], w) {
			t.Errorf("call %d = %q, want prefix %q", i, g.calls[i], w)
		}
	}

	// The row, the sync after the merge, and the history.
	edits := kcall(t, f.r, "Viewer", http.MethodGet, base+"?entity_type=feature&code=A01.03", nil, http.StatusOK)["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("edits %v", edits)
	}
	e := edits[0].(map[string]any)
	if e["state"] != "merged" || e["merge_sha"] != mergedSHA || e["pr_url"] != "https://github.com/o/auto-test/pull/9" || e["entity_code"] != "A01.03" {
		t.Fatalf("edit %v", e)
	}
	var status, asOf string
	if err := f.r.db.QueryRow(context.Background(), `SELECT release_status, COALESCE(status_as_of, '') FROM kb_features WHERE product_id = ? AND code = 'A01.03'`, f.pid).Scan(&status, &asOf); err != nil {
		t.Fatal(err)
	}
	if status != "PROD" || asOf != e["after"].(map[string]any)["status_as_of"] {
		t.Fatalf("after the sync: %s %s", status, asOf)
	}
	hist := kcall(t, f.r, "Viewer", http.MethodGet, f.base()+"/features/A01.03/history", nil, http.StatusOK)["history"].([]any)
	var sawEdit, sawSync bool
	for _, h := range hist {
		m := h.(map[string]any)
		sawEdit = sawEdit || (m["source"] == "edit" && m["pr_url"] == "https://github.com/o/auto-test/pull/9")
		sawSync = sawSync || (m["source"] == "sync" && m["status"] == "PROD" && m["prev_status"] == "DEV-DONE")
	}
	if !sawEdit || !sawSync {
		t.Fatalf("history %v", hist)
	}
	tree := kcall(t, f.r, "Viewer", http.MethodGet, f.base()+"/tree", nil, http.StatusOK)
	if !strings.Contains(fmt.Sprint(tree), "updated_at") {
		t.Fatal("tree features lack updated_at")
	}
}

func TestCatalogEditMergeFailureKeepsThePR(t *testing.T) {
	f, g := newCatalogFix(t)
	g.mergeErr = fmt.Errorf("merge conflict")
	out := kcall(t, f.r, "QA", http.MethodPost, f.base()+"/catalog/edits", map[string]any{"kind": "feature_status", "code": "A01.03", "feature": map[string]any{"status": "PROD"}}, http.StatusAccepted)
	if st := f.waitJob(t, out["job_id"].(string)); st != "failed" {
		t.Fatalf("job %s", st)
	}
	var state, pr, msg string
	_ = f.r.db.QueryRow(context.Background(), `SELECT state, pr_url, error FROM kb_catalog_edits WHERE product_id = ?`, f.pid).Scan(&state, &pr, &msg)
	if state != "failed" || pr == "" || !strings.Contains(msg, "stays open") {
		t.Fatalf("row %s %s %s", state, pr, msg)
	}
	// The failed edit does not block the next one.
	kcall(t, f.r, "QA", http.MethodPost, f.base()+"/catalog/edits", map[string]any{"kind": "module_update", "code": "A01", "name": "Patients"}, http.StatusAccepted)
}

func TestCatalogEditGuardNeedsAutomationRepoForMerge(t *testing.T) {
	if err := writeAllowed(false, true, RepoOpMerge); err == nil {
		t.Fatal("merge allowed on a non-automation repo")
	}
	if err := writeAllowed(true, false, RepoOpMerge); err != nil {
		t.Fatal(err)
	}
	_ = knowledge.EditFeatureStatus
}
