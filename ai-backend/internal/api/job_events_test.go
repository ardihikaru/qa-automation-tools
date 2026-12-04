package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// GITLAB_MERGE_REQUESTS.md §5.3: an approve on a GitLab job is gated (uncached) on both doors; a
// refusal records nothing and leaves the job waiting; reject is not gated; an ok gate records it.
func TestApprovalGate(t *testing.T) {
	f := relayFixture(t)
	withGitHosts(t, "git.example.com")
	must(t, f.d, `INSERT INTO product_repos (product_id, name, repo_url, root_dir, is_main, is_automation) VALUES (1,'auto','https://git.example.com/group/auto','auto-dir',1,1)`)
	fresh := false
	f.r.prWriteReady = func(_ context.Context, _ string, fr bool) error {
		fresh = fr
		return &repopool.HostError{Kind: repopool.ErrWriteTokenRejected, Host: "git.example.com"}
	}
	// The dashboard door.
	w, _ := postAnswer(f.r, asUser("QA"), `{"decision":"approve","text":"ok","via":"job-page"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"write_token_rejected"`) || !fresh {
		t.Fatalf("dashboard approve: %d %s fresh=%v", w.Code, w.Body.String(), fresh)
	}
	if a := readApproval(t, f.d, "qa-job-r-pr"); a.status != "open" {
		t.Fatalf("a refused approve recorded %q", a.status)
	}
	// The GAOS door.
	ans := inboundCall(f.r, "POST", "/api/v1/gaos/inbox-answer", "Bearer "+inboundTok, `{"externalId":"qa-job-r-pr","productId":"p-6","status":"answered","optionLabel":"Approve","text":"lgtm","source":`+relaySource+`}`)
	if ans.Code != http.StatusConflict || !strings.Contains(ans.Body.String(), `"code":"write_token_rejected"`) {
		t.Fatalf("GAOS approve: %d %s", ans.Code, ans.Body.String())
	}
	if a := readApproval(t, f.d, "qa-job-r-pr"); a.status != "open" {
		t.Fatalf("a refused GAOS approve recorded %q", a.status)
	}
	// An ok gate: the approval is recorded.
	f.r.prWriteReady = func(context.Context, string, bool) error { return nil }
	w, _ = postAnswer(f.r, asUser("QA"), `{"decision":"approve","text":"ok","via":"job-page"}`)
	if w.Code >= 300 {
		t.Fatalf("ok gate: %d %s", w.Code, w.Body.String())
	}
	if a := readApproval(t, f.d, "qa-job-r-pr"); a.status != "approved" {
		t.Fatalf("approval %q", a.status)
	}
}

// Reject is never gated.
func TestApprovalGateSkipsReject(t *testing.T) {
	f := relayFixture(t)
	withGitHosts(t, "git.example.com")
	must(t, f.d, `INSERT INTO product_repos (product_id, name, repo_url, root_dir, is_main, is_automation) VALUES (1,'auto','https://git.example.com/group/auto','auto-dir',1,1)`)
	f.r.prWriteReady = func(context.Context, string, bool) error {
		return &repopool.HostError{Kind: repopool.ErrWriteTokenRejected, Host: "git.example.com"}
	}
	w, _ := postAnswer(f.r, asUser("QA"), `{"decision":"reject","text":"no","via":"job-page"}`)
	if w.Code >= 300 {
		t.Fatalf("reject: %d %s", w.Code, w.Body.String())
	}
	if a := readApproval(t, f.d, "qa-job-r-pr"); a.status != "rejected" {
		t.Fatalf("reject recorded %q", a.status)
	}
}
