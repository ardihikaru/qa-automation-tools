package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
)

func TestAutomationReviewAPI(t *testing.T) {
	r := newDBRouter(t)
	golden := loadGolden(t)
	sha := "5a3c1e0000000000000000000000000000000000"
	sy := knowledge.NewSyncer(r.db, nil, nil)
	sy.ReadTree = func(context.Context, int, string, string, func(string) bool, int64) (string, map[string][]byte, error) {
		files := map[string][]byte{}
		for k, v := range golden {
			files[k] = v
		}
		return sha, files, nil
	}
	r.SetKnowledge(sy)
	p := createSUT(t, r)
	base := fmt.Sprintf("/api/products/%d/knowledge", p.ID)
	kcall(t, r, "Admin", http.MethodPut, fmt.Sprintf("/api/products/%d", p.ID), map[string]any{"knowledge_format": knowledge.TestCatalogFormatName}, http.StatusOK)
	sync := func() {
		t.Helper()
		st := kcall(t, r, "QA", http.MethodPost, base+"/sync", nil, http.StatusAccepted)
		if s := waitKB(t, r, base, st["sync_id"].(float64)); s["status"] != "succeeded" {
			t.Fatalf("sync: %v", s)
		}
	}
	sync()

	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := r.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE kb_test_cases SET automated = 0 WHERE product_id = ?`, p.ID)
	list := kcall(t, r, "Viewer", http.MethodGet, base+"/test-cases?page_size=3", nil, http.StatusOK)
	total := list["total"].(float64)
	code := func(i int) string { return list["items"].([]any)[i].(map[string]any)["code"].(string) }
	c1, c2, c3 := code(0), code(1), code(2)
	count := func(q string) float64 {
		t.Helper()
		return kcall(t, r, "Viewer", http.MethodGet, base+"/test-cases?blocker="+q, nil, http.StatusOK)["total"].(float64)
	}
	review := func(c string) map[string]any {
		t.Helper()
		m, _ := kcall(t, r, "Viewer", http.MethodGet, base+"/test-cases/"+c, nil, http.StatusOK)["automation_review"].(map[string]any)
		return m
	}
	if review(c1) != nil || count("unreviewed") != total {
		t.Fatal("a fresh case must be unreviewed")
	}

	ann := auth.User{ID: "u-ann", FullName: "Ann", Role: "QA"}
	url := base + "/test-cases/" + c1 + "/automation-review"
	b := func(kind, ref, detail string) map[string]any {
		return map[string]any{"kind": kind, "ref": ref, "detail": detail}
	}
	two := map[string]any{"blockers": []any{b("role", "Cashier", "No cashier login"), b("data", "", " No bill on staging "), b("role", "Cashier", "No cashier login")}}

	vcall(t, r, auth.User{ID: "v", Role: "Viewer"}, http.MethodPut, url, two, http.StatusForbidden)
	for _, bad := range []any{`{}`, `{"blockers":{}}`, `{"blockers":[],"x":1}`,
		map[string]any{"blockers": []any{b("nope", "", "x")}}, map[string]any{"blockers": []any{b("role", "", " ")}},
		map[string]any{"blockers": []any{b("role", "", strings.Repeat("x", 301))}}} {
		vcall(t, r, ann, http.MethodPut, url, bad, http.StatusBadRequest)
	}
	vcall(t, r, ann, http.MethodPut, base+"/test-cases/NOPE-999/automation-review", two, http.StatusNotFound)

	// Several blockers on one case; the duplicate is dropped and the text trimmed.
	got := vcall(t, r, ann, http.MethodPut, url, two, http.StatusOK)
	bl := got["blockers"].([]any)
	if len(bl) != 2 || bl[1].(map[string]any)["detail"] != "No bill on staging" || got["reviewed_by_name"] != "Ann" || got["stale"] != false {
		t.Fatalf("review: %v", got)
	}

	// Bulk, with an unknown code reported.
	bulk := vcall(t, r, ann, http.MethodPost, base+"/test-cases/automation-reviews", map[string]any{"reviews": []any{
		map[string]any{"code": c2, "blockers": []any{}}, map[string]any{"code": "TC-NOPE-999", "blockers": []any{}}}}, http.StatusOK)
	if bulk["saved"] != float64(1) || len(bulk["missing"].([]any)) != 1 {
		t.Fatalf("bulk: %v", bulk)
	}
	vcall(t, r, ann, http.MethodPost, base+"/test-cases/automation-reviews", `{"reviews":[]}`, http.StatusBadRequest)
	vcall(t, r, ann, http.MethodPost, base+"/test-cases/automation-reviews", map[string]any{"reviews": []any{map[string]any{"code": c2}}}, http.StatusBadRequest)

	for q, want := range map[string]float64{"any": 1, "role": 1, "data": 1, "defect": 0, "none": 1, "unreviewed": total - 2} {
		if n := count(q); n != want {
			t.Errorf("blocker=%s: %v, want %v", q, n, want)
		}
	}
	kcall(t, r, "Viewer", http.MethodGet, base+"/test-cases?blocker=nope", nil, http.StatusBadRequest)

	// A knowledge sync keeps the reviews.
	sha = "6b3c1e0000000000000000000000000000000000"
	sync()
	exec(`UPDATE kb_test_cases SET automated = 0 WHERE product_id = ?`, p.ID)
	if len(review(c1)["blockers"].([]any)) != 2 {
		t.Fatal("a sync must not remove the blockers")
	}

	// A changed scenario makes it stale; an automated case shows none.
	exec(`UPDATE kb_test_cases SET scenario = 'changed' WHERE product_id = ? AND code = ?`, p.ID, c1)
	if review(c1)["stale"] != true {
		t.Fatal("a changed scenario must make the review stale")
	}
	exec(`UPDATE kb_test_cases SET automated = 1 WHERE product_id = ? AND code = ?`, p.ID, c1)
	if review(c1) != nil || count("any") != 0 {
		t.Fatal("an automated case has no blockers")
	}
	vcall(t, r, ann, http.MethodPut, base+"/test-cases/"+c2+"/automation-review", `{"blockers":null}`, http.StatusOK)
	if review(c2) != nil || review(c3) != nil {
		t.Fatal("null must remove the review")
	}
}

// A repo refresh removes clean worktrees it does not list, so it must wait for the product's jobs.
func TestRepoSyncRefusedWhileJobActive(t *testing.T) {
	r := newDBRouter(t)
	p := createSUT(t, r)
	ctx := context.Background()
	if _, err := r.db.Exec(ctx, `INSERT INTO job_runs (id, type, status, payload) VALUES ('job-busy', 'case_create', 'running', JSON_OBJECT('product_id', ?))`, p.ID); err != nil {
		t.Fatal(err)
	}
	full, err := fetchProduct(ctx, r.db, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The nil repo pool proves the refusal comes before any git work.
	_, err = r.runSync(ctx, r.db, full, full.Repos[0], false)
	ae, ok := err.(*apiError)
	if !ok || ae.status != http.StatusConflict || !strings.Contains(ae.msg, "job-busy") {
		t.Fatalf("want 409 naming the job, got %v", err)
	}
}
