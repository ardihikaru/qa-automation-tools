package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/config"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/epicauto"
)

func aiSwitchCall(r *Router, role, method, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/settings/ai", strings.NewReader(body))
	req = req.WithContext(auth.SetUser(req.Context(), &auth.User{ID: "u1", Role: role}))
	rec := httptest.NewRecorder()
	r.handleSettingsAI(rec, req)
	return rec
}

func TestAISwitchGuardsWithoutADatabase(t *testing.T) {
	r := &Router{}
	if r.AIEnabled() {
		t.Fatal("no database must mean off")
	}
	if c := aiSwitchCall(r, "QA", http.MethodPut, `{"enabled":true}`).Code; c != http.StatusForbidden {
		t.Fatalf("QA: %d", c)
	}
	if c := aiSwitchCall(r, "Admin", http.MethodPost, ``).Code; c != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", c)
	}
	for _, body := range []string{`{}`, `{"enabled":"yes"}`, `{"enabled":true,"x":1}`} {
		if c := aiSwitchCall(r, "DevOps", http.MethodPut, body).Code; c != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, c)
		}
	}
	if c := aiSwitchCall(r, "Admin", http.MethodPut, `{"enabled":true}`).Code; c != http.StatusServiceUnavailable {
		t.Fatalf("no DB: %d", c)
	}
}

func TestAISwitchIsOffByDefaultAndRoundTrips(t *testing.T) {
	r, _ := epicFixture(t)
	if r.AIEnabled() {
		t.Fatal("a fresh database must have AI off")
	}
	for _, on := range []string{"true", "false"} {
		if w := aiSwitchCall(r, "Admin", http.MethodPut, `{"enabled":`+on+`}`); w.Code != http.StatusOK {
			t.Fatalf("put %s: %d %s", on, w.Code, w.Body)
		}
		if got := aiSwitchCall(r, "Viewer", http.MethodGet, ``).Body.String(); !strings.Contains(got, `"enabled":`+on) {
			t.Fatalf("get after %s: %s", on, got)
		}
	}
}

func TestAIOffRefusesWorkThatNeedsAModel(t *testing.T) {
	r, d := epicFixture(t)
	ctx := context.Background()
	r.aiService = ai.NewFromConfig(config.AIConfig{Provider: "ai-manager", ManagerURL: "http://127.0.0.1:1", ManagerLoginID: "x", ManagerSecretKey: "y", ManagerProvider: "claude-ardi"})
	r.aiService.SetGate(r.AIEnabled)

	for _, action := range []string{"create-automation", "update-automation"} {
		res := r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-001", Action: action, TriggeredBy: "u1"})
		if res.Err == nil || res.Err.Code != codeAIDisabled {
			t.Fatalf("%s = %+v, want ai_disabled", action, res.Err)
		}
	}
	// running an existing spec needs no model: it is refused for another reason or accepted
	if res := r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-001", Action: "run", TriggeredBy: "u1"}); res.Err != nil && res.Err.Code == codeAIDisabled {
		t.Fatal("run must not depend on the AI switch")
	}

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"decision":"changes","text":"redo"}`))
	req = req.WithContext(auth.SetUser(req.Context(), &auth.User{ID: "u1", Role: "QA"}))
	w := httptest.NewRecorder()
	r.handleJobApproval(w, req, "j1")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), codeAIDisabled) {
		t.Fatalf("needs changes = %d %s, want 503 ai_disabled", w.Code, w.Body)
	}
	changed, current, err := r.applyGaosAnswer(ctx, d, "qa-j1-pr", "j1", caseauto.ApprovalChanges, "redo", nil, "answered in the GAOS Inbox")
	if changed || current != caseauto.ApprovalOpen || err == nil {
		t.Fatalf("GAOS needs changes = %v %q %v, want refused and still open", changed, current, err)
	}

	// an epic batch waits instead of failing its cases
	addCase(t, d, "TC-AUTH-001", "AUTH", "planned", "", "P0", `[]`)
	b := newBatch(t, d, "TC-AUTH-001")
	r.epicStep(ctx, d, b)
	if st, note := batchStatus(t, d, b.ID); st != epicauto.BatchRunning || note != ai.ErrDisabled.Error() {
		t.Fatalf("batch = %q (%q), want running with the switch as its note", st, note)
	}
}
