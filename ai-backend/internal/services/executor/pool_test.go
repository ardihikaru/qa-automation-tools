package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeWorkerServer(t *testing.T, activeCount, queuedCount, maxConc int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(HealthInfo{
				Status:         "ok",
				Busy:           activeCount >= maxConc,
				ActiveCount:    activeCount,
				Queued:         queuedCount,
				MaxConcurrency: maxConc,
				MaxQueue:       10,
				Chromium:       "installed",
			})
		case "/v1/queue":
			active := make([]QueueJobSummary, activeCount)
			for i := range active {
				active[i] = QueueJobSummary{ID: "run-a", JobID: "job-a", Type: "case_run", CaseCode: "TC-A-001"}
			}
			queued := make([]QueueJobSummary, queuedCount)
			for i := range queued {
				queued[i] = QueueJobSummary{ID: "run-q", JobID: "job-q", Type: "case_run", CaseCode: "TC-A-002", Position: i + 1}
			}
			_ = json.NewEncoder(w).Encode(QueueSnapshot{
				MaxConcurrency: maxConc,
				MaxQueue:       10,
				Active:         active,
				Queued:         queued,
			})
		case "/v1/smoke-test":
			_ = json.NewEncoder(w).Encode(SmokeTestResult{
				OK:             true,
				DurationMs:     420,
				BrowserVersion: "147.0.0.0",
				Seed:           "deadbeef (3+4=7)",
				Steps:          []SmokeTestStep{{Name: "Launch headless Chromium", OK: true, DurationMs: 200}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestPoolFallbackStatusesAndPick(t *testing.T) {
	srv := fakeWorkerServer(t, 1, 2, 2)
	defer srv.Close()

	c := New(Config{URL: srv.URL, Token: "test-token-1234567890123456789012"})
	pool := NewPool(nil, c, srv.URL)

	sts, err := pool.Statuses(context.Background())
	if err != nil {
		t.Fatalf("Statuses: %v", err)
	}
	if len(sts) != 1 {
		t.Fatalf("expected 1 fallback worker, got %d", len(sts))
	}
	if sts[0].Status != "ok" || sts[0].ActiveCount != 1 || sts[0].QueuedCount != 2 || sts[0].MaxConcurrency != 2 {
		t.Fatalf("unexpected status: %+v", sts[0])
	}

	picked, err := pool.Pick(context.Background(), false)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if picked.ID != EnvDefaultWorkerID || !picked.IsLocal {
		t.Fatalf("unexpected picked worker: %+v", picked)
	}

	name, smoke, err := pool.SmokeTestWorker(context.Background(), EnvDefaultWorkerID)
	if err != nil {
		t.Fatalf("SmokeTestWorker: %v", err)
	}
	if name != "local-default" || !smoke.OK || len(smoke.Steps) != 1 {
		t.Fatalf("unexpected smoke result: name=%q %+v", name, smoke)
	}
}
