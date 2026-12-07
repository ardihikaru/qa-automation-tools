package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/executor"
)

// fakeReportExecutor serves /v1/runs/run-1/report/{index.html,data/v.webm} with the bearer "t".
func fakeReportExecutor(t *testing.T, seen *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Method+" "+r.URL.EscapedPath()+" range="+r.Header.Get("Range"))
		if r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Set-Cookie", "leak=1")
		w.Header().Set("X-Internal", "secret")
		switch r.URL.Path {
		case "/v1/runs/run-1/report/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>report</html>"))
		case "/v1/runs/run-1/report/data/v.webm":
			w.Header().Set("Content-Type", "video/webm")
			w.Header().Set("Content-Range", "bytes 2-5/10")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("2345"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func reportRouter(t *testing.T, url string, jobs ...*jobRecord) *Router {
	t.Helper()
	r := NewRouter(nil, nil, nil, nil)
	r.SetExecutor(executor.New(executor.Config{URL: url, Token: "t"}), time.Minute)
	for _, j := range jobs {
		r.jobs.jobs[j.ID] = j
	}
	return r
}

func TestJobReportHTMLFromResultAndPayload(t *testing.T) {
	run := &jobRecord{ID: "a", Result: map[string]interface{}{"executor_run_id": "run-1", "report_html": map[string]interface{}{"available": true}}}
	if got := jobReportHTML(run); got["executor_run_id"] != "run-1" || got["available"] != true {
		t.Fatalf("case_run: %v", got)
	}
	create := &jobRecord{ID: "b", Payload: map[string]interface{}{"report_html": map[string]interface{}{"executor_run_id": "run-2", "available": false, "reason": "too large"}},
		Result: map[string]interface{}{"executor_run_id": "run-1", "report_html": map[string]interface{}{"available": true}}}
	if got := jobReportHTML(create); got["executor_run_id"] != "run-2" {
		t.Fatalf("case_create should prefer the payload: %v", got)
	}
	if jobReportHTML(&jobRecord{ID: "c", Result: map[string]interface{}{"executor_run_id": "run-1"}}) != nil {
		t.Fatal("no report_html means nil")
	}
}

func TestJobReportProxiesWithHeadersAndRange(t *testing.T) {
	var seen []string
	fake := fakeReportExecutor(t, &seen)
	defer fake.Close()
	job := &jobRecord{ID: "job-1", Type: "case_run", Result: map[string]interface{}{"executor_run_id": "run-1", "report_html": map[string]interface{}{"available": true}}}
	r := reportRouter(t, fake.URL, job)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/job-1/report/index.html", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "<html>report</html>" {
		t.Fatalf("index: %d %q", rec.Code, rec.Body.String())
	}
	h := rec.Header()
	if !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers: %v", h)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("csp: %q", csp)
	}
	if h.Get("Set-Cookie") != "" || h.Get("X-Internal") != "" {
		t.Fatalf("executor headers leaked: %v", h)
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/jobs/job-1/report/data/v.webm", nil)
	req.Header.Set("Range", "bytes=2-5")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" || rec.Header().Get("Content-Range") != "bytes 2-5/10" {
		t.Fatalf("range: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if last := seen[len(seen)-1]; last != "GET /v1/runs/run-1/report/data/v.webm range=bytes=2-5" {
		t.Fatalf("executor request: %s", last)
	}
}

func TestJobReportRefusals(t *testing.T) {
	var seen []string
	fake := fakeReportExecutor(t, &seen)
	defer fake.Close()
	ok := &jobRecord{ID: "job-1", Result: map[string]interface{}{"executor_run_id": "run-1", "report_html": map[string]interface{}{"available": true}}}
	withheld := &jobRecord{ID: "job-2", Result: map[string]interface{}{"executor_run_id": "run-2", "report_html": map[string]interface{}{"available": false, "reason": "withheld: secret found in the test output"}}}
	none := &jobRecord{ID: "job-3", Result: map[string]interface{}{"executor_run_id": "run-3"}}
	expired := &jobRecord{ID: "job-4", Result: map[string]interface{}{"executor_run_id": "run-gone", "report_html": map[string]interface{}{"available": true}}}
	r := reportRouter(t, fake.URL, ok, withheld, none, expired)

	cases := []struct {
		method, path string
		code         int
		body         string
	}{
		{http.MethodGet, "/api/jobs/job-2/report/index.html", 404, "withheld: secret found"},
		{http.MethodGet, "/api/jobs/job-3/report/index.html", 404, "no test report"},
		{http.MethodGet, "/api/jobs/job-9/report/index.html", 404, "Job not found"},
		{http.MethodGet, "/api/jobs/job-4/report/index.html", 404, "expired"},
		{http.MethodGet, "/api/jobs/job-1/report/data/missing.png", 404, "Not found"},
		{http.MethodGet, "/api/jobs/job-1/report/a//b", 404, "Not found"},
		{http.MethodGet, "/api/jobs/job-1/report/data/./x", 404, "Not found"},
		{http.MethodPost, "/api/jobs/job-1/report/index.html", 405, ""},
	}
	before := len(seen)
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(c.method, "/", nil)
		req.URL.Path = c.path // bypass httptest's path cleaning so "//" and "." reach the router
		r.ServeHTTP(rec, req)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) {
			t.Errorf("%s %s: %d %q", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	// Only the two lookups that pass every local check reach the executor.
	if got := len(seen) - before; got != 2 {
		t.Errorf("executor calls: %d %v", got, seen[before:])
	}

	r2 := NewRouter(nil, nil, nil, nil)
	r2.jobs.jobs["job-1"] = ok
	rec := httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/job-1/report/index.html", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no executor: %d", rec.Code)
	}
}

func TestCleanReportPath(t *testing.T) {
	for _, p := range []string{"index.html", "data/a1b2.png", "trace/index.html"} {
		if _, ok := cleanReportPath(p); !ok {
			t.Errorf("%q refused", p)
		}
	}
	for _, p := range []string{"", "../x", "a/../b", "./a", "a//b", "a/", "/a", "a\\b", "a\x00b", strings.Repeat("a", 513)} {
		if _, ok := cleanReportPath(p); ok {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestJobReportPerRunRoute(t *testing.T) {
	var seen []string
	fake := fakeReportExecutor(t, &seen)
	defer fake.Close()
	job := &jobRecord{ID: "job-1", Type: "case_create", Payload: map[string]interface{}{"report_html": map[string]interface{}{"executor_run_id": "run-1", "available": true, "repair": 1}}}
	r := reportRouter(t, fake.URL, job)

	// The latest run by id needs no run history.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/job-1/reports/run-1/index.html", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "<html>report</html>" {
		t.Fatalf("latest by id: %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("csp missing")
	}
	// An earlier run must be found in pw_runs for this job; without a database it is not.
	before := len(seen)
	for _, p := range []string{"/api/jobs/job-1/reports/run-0/index.html", "/api/jobs/job-1/reports/run_bad!/index.html", "/api/jobs/job-1/reports/run-1/../x"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = p
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Body.String())
		}
	}
	if len(seen) != before {
		t.Errorf("refused runs reached the executor: %v", seen[before:])
	}
}
