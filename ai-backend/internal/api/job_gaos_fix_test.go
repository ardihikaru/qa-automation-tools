package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/gaossync"
	"github.com/qa-automation/ai-backend/internal/testdb"
)

func TestJobGAOSFixLifecycle(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	if _, err := d.Exec(ctx,
		`INSERT INTO products (id, name, repo_url, staging_url, root_dir, branch) VALUES (3, 'SUT', 'https://example.org/r', 'https://stag.example.org', 'r', 'main')`); err != nil {
		t.Fatalf("insert product: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO product_settings (product_id, gaos_integrated, gaos_product_id) VALUES (3, 1, 'p-6')`); err != nil {
		t.Fatalf("insert settings: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO job_runs (id, type, status, payload, error) VALUES ('job-blk-1', 'case_create', 'failed', '{"product_id":3,"case_code":"TC-AUDLOG-010"}', 'the spec role answered BLOCKED: missing account')`); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO job_events (job_id, seq, at, level, step, message) VALUES ('job-blk-1', 1, UTC_TIMESTAMP(3), 'error', 'blocked', 'missing staging non-admin account')`); err != nil {
		t.Fatalf("insert event: %v", err)
	}

	var inboxStatus atomic.Value
	inboxStatus.Store("open")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/products/p-6/inbox":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"ei-1","externalId":"qa-blocked-job-blk-1","status":"open","created":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/products/p-6/readonly-links":
			_, _ = w.Write([]byte(`{"url":"https://gaos.example.org/app/ro/v1.tok.sig","expiresAt":1800000000}`))
		case r.Method == http.MethodGet && r.URL.Path == "/products/p-6/inbox/qa-blocked-job-blk-1":
			st := inboxStatus.Load().(string)
			if st == "answered" {
				_, _ = w.Write([]byte(`{"externalId":"qa-blocked-job-blk-1","status":"answered","optionLabel":"Fixed — ready to retry"}`))
			} else {
				_, _ = w.Write([]byte(`{"externalId":"qa-blocked-job-blk-1","status":"` + st + `"}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	syncer := gaossync.New(d, srv.URL, "gaos_test_token_0123456789abcdef0123456789")
	r := NewRouter(d, nil, nil, nil)
	r.SetGAOS(syncer)

	// 1. Initial GET is idle.
	m := getJSON(t, r, "/api/jobs/job-blk-1/gaos-fix", http.StatusOK)
	if m["status"] != gaosFixIdle {
		t.Fatalf("initial status = %v, want idle", m["status"])
	}

	// 2. POST triggers GAOS Inbox -> status=running + readonly_url.
	req := httptest.NewRequest(http.MethodPost, "/api/jobs/job-blk-1/gaos-fix", strings.NewReader(`{"mode":"inbox"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST status = %d body=%s", w.Code, w.Body.String())
	}
	var postResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &postResp)
	if postResp["status"] != gaosFixRunning || postResp["readonly_url"] != "https://gaos.example.org/app/ro/v1.tok.sig" {
		t.Fatalf("unexpected POST reply: %+v", postResp)
	}

	// 3. Duplicate POST while running -> 409 Conflict.
	reqDup := httptest.NewRequest(http.MethodPost, "/api/jobs/job-blk-1/gaos-fix", strings.NewReader(`{"mode":"inbox"}`))
	reqDup.Header.Set("Content-Type", "application/json")
	wDup := httptest.NewRecorder()
	r.ServeHTTP(wDup, reqDup)
	if wDup.Code != http.StatusConflict {
		t.Fatalf("duplicate POST while running = %d, want 409", wDup.Code)
	}

	// 4. GAOS expires -> GET flips to failed -> re-trigger succeeds!
	inboxStatus.Store("expired")
	mExp := getJSON(t, r, "/api/jobs/job-blk-1/gaos-fix", http.StatusOK)
	if mExp["status"] != gaosFixFailed {
		t.Fatalf("expired status = %v, want failed", mExp["status"])
	}
	inboxStatus.Store("open")
	reqRetry := httptest.NewRequest(http.MethodPost, "/api/jobs/job-blk-1/gaos-fix", strings.NewReader(`{"mode":"inbox"}`))
	reqRetry.Header.Set("Content-Type", "application/json")
	wRetry := httptest.NewRecorder()
	r.ServeHTTP(wRetry, reqRetry)
	if wRetry.Code != http.StatusOK {
		t.Fatalf("re-trigger after failed = %d body=%s", wRetry.Code, wRetry.Body.String())
	}

	// 5. GAOS answers -> GET flips to resolved -> further POST returns 409.
	inboxStatus.Store("answered")
	mDone := getJSON(t, r, "/api/jobs/job-blk-1/gaos-fix", http.StatusOK)
	if mDone["status"] != gaosFixResolved || mDone["answer"] != "Fixed — ready to retry" {
		t.Fatalf("resolved reply = %+v", mDone)
	}
	reqAfter := httptest.NewRequest(http.MethodPost, "/api/jobs/job-blk-1/gaos-fix", strings.NewReader(`{"mode":"inbox"}`))
	reqAfter.Header.Set("Content-Type", "application/json")
	wAfter := httptest.NewRecorder()
	r.ServeHTTP(wAfter, reqAfter)
	if wAfter.Code != http.StatusConflict {
		t.Fatalf("POST after resolved = %d, want 409", wAfter.Code)
	}
}
