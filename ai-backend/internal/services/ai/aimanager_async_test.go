package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
)

// asyncServer fakes ai-manager's request-reply mode: POST /v1/chat answers 202,
// GET /v1/requests/{id} answers "pending" once, then "processing" for `pending`
// more polls, then "completed" (finalStatus 200) or "failed"; the result endpoint
// answers finalStatus/finalBody.
type asyncServer struct {
	t           *testing.T
	pending     int
	finalStatus int
	finalBody   string

	mu      sync.Mutex
	id      string // X-Request-ID seen on the submit
	polls   int    // status polls received
	posted  int    // submits received
	results int    // result fetches received
}

func (s *asyncServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Every call must be authenticated and carry the request ID.
	if u, _, ok := r.BasicAuth(); !ok || u != "qa" {
		s.t.Errorf("missing basic auth on %s %s", r.Method, r.URL.Path)
	}
	id := r.Header.Get(aiManagerRequestIDHeader)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat":
		// Submit: remember the ID and queue the job.
		if id == "" {
			s.t.Errorf("submit without %s", aiManagerRequestIDHeader)
		}
		s.id, s.posted = id, s.posted+1
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"request_id":"` + id + `","status":"pending"}`))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/requests/"+s.id:
		// Status: processing while pending, then completed or failed.
		s.polls++
		switch {
		case s.polls <= s.pending:
			_, _ = w.Write([]byte(`{"status":"processing"}`))
		case s.finalStatus == http.StatusOK:
			_, _ = w.Write([]byte(`{"status":"completed"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"failed","http_status":502,"error":"provider failed"}`))
		}
	case r.Method == http.MethodGet && r.URL.Path == "/v1/requests/"+s.id+"/result":
		// Result: the final reply, same shape as a synchronous call.
		s.results++
		w.WriteHeader(s.finalStatus)
		_, _ = w.Write([]byte(s.finalBody))
	default:
		s.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// fastPoll shortens the poll interval for the duration of a test.
func fastPoll(t *testing.T) {
	t.Helper()
	old := aiManagerPollInterval
	aiManagerPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { aiManagerPollInterval = old })
}

func TestAIManagerAsyncSuccess(t *testing.T) {
	fastPoll(t)
	s := &asyncServer{t: t, pending: 2, finalStatus: 200,
		finalBody: `{"text":"Jakarta.","provider":"antigravity","model":"gemini","input_tokens":6,"output_tokens":2}`}
	p := newTestManager(t, s.handler, 5*time.Second)

	res, err := p.Chat(context.Background(), []models.Message{{Role: "user", Content: "capital?"}}, ChatOpts{})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if res.Text != "Jakarta." || res.InputTokens != 6 {
		t.Errorf("unexpected result: %+v", res)
	}
	// One submit, status polls until the third said completed, one result fetch.
	if s.posted != 1 || s.polls != 3 || s.results != 1 {
		t.Errorf("posted=%d polls=%d results=%d, want 1, 3 and 1", s.posted, s.polls, s.results)
	}
}

func TestAIManagerAsyncFailedResult(t *testing.T) {
	fastPoll(t)
	s := &asyncServer{t: t, pending: 1, finalStatus: 502, finalBody: `{"error":"provider failed"}`}
	p := newTestManager(t, s.handler, 5*time.Second)

	_, err := p.Chat(context.Background(), []models.Message{{Role: "user", Content: "x"}}, ChatOpts{})
	if err == nil || !strings.Contains(err.Error(), "status 502: provider failed") {
		t.Fatalf("got %v, want status 502 error", err)
	}
}

func TestAIManagerAsyncContextDeadline(t *testing.T) {
	fastPoll(t)
	// The job never finishes: the call must stop at the context deadline and name the ID.
	s := &asyncServer{t: t, pending: 1 << 30, finalStatus: 200}
	p := newTestManager(t, s.handler, 5*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, err := p.Chat(ctx, []models.Message{{Role: "user", Content: "x"}}, ChatOpts{})
	if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), s.id) {
		t.Fatalf("got %v, want still-running error with the request ID", err)
	}
}

func TestChainProviderAsync(t *testing.T) {
	fastPoll(t)
	s := &asyncServer{t: t, pending: 1, finalStatus: 200,
		finalBody: `{"text":"ok","provider":"claude-v3","model":"sonnet"}`}
	srv := httptest.NewServer(http.HandlerFunc(s.handler))
	t.Cleanup(srv.Close)

	// Call the chain step directly against a Basic-auth profile pointing at the fake.
	c := &ChainProvider{client: srv.Client()}
	prof := Profile{BaseURL: srv.URL + "/", AuthType: ProfileAuthBasic}
	creds := ProfileCredentials{LoginID: "qa", SecretKey: "s3cret"}
	res, kind, err := c.callStep(context.Background(), prof, creds, FallbackStep{Provider: "claude-v3"},
		"sonnet", "qa-automation", []models.Message{{Role: "user", Content: "x"}}, ChatOpts{})
	if err != nil || kind != "" {
		t.Fatalf("callStep: kind=%q err=%v", kind, err)
	}
	if res.Text != "ok" || res.Provider != "claude-v3" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestRetryAfter(t *testing.T) {
	for h, want := range map[string]time.Duration{
		"":    aiManagerPollInterval,
		"x":   aiManagerPollInterval,
		"0":   aiManagerPollInterval,
		"3":   3 * time.Second,
		"600": aiManagerMaxPoll,
	} {
		if got := retryAfter(h); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", h, got, want)
		}
	}
}

// statusLog collects reported statuses; the poll loop calls it from one goroutine.
type statusLog struct{ got []RequestStatus }

func (l *statusLog) add(st RequestStatus) { l.got = append(l.got, st) }

func (l *statusLog) names() string {
	out := make([]string, len(l.got))
	for i, st := range l.got {
		out[i] = st.Status
	}
	return strings.Join(out, ",")
}

func TestAIManagerAsyncReportsStatuses(t *testing.T) {
	fastPoll(t)
	for _, tc := range []struct {
		name        string
		finalStatus int
		want        string
	}{
		{"completed", 200, "pending,processing,completed"},
		{"failed", 502, "pending,processing,failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &asyncServer{t: t, pending: 2, finalStatus: tc.finalStatus, finalBody: `{"text":"ok","error":"provider failed"}`}
			srv := httptest.NewServer(http.HandlerFunc(s.handler))
			t.Cleanup(srv.Close)
			var log statusLog
			auth := func(r *http.Request) { r.SetBasicAuth("qa", "x") }
			status, _, err := aiManagerAsyncCall(context.Background(), srv.Client(), srv.URL, auth, []byte(`{}`), 1<<20, log.add)
			if err != nil || status != tc.finalStatus {
				t.Fatalf("status=%d err=%v", status, err)
			}
			// Repeated "processing" polls are reported once.
			if got := log.names(); got != tc.want {
				t.Errorf("statuses %q, want %q", got, tc.want)
			}
			last := log.got[len(log.got)-1]
			if last.RequestID != s.id || last.HTTPStatus != tc.finalStatus {
				t.Errorf("last update %+v, want id %s and http %d", last, s.id, tc.finalStatus)
			}
		})
	}
}

func TestAIManagerAsyncReportsAbandoned(t *testing.T) {
	fastPoll(t)
	s := &asyncServer{t: t, pending: 1 << 30, finalStatus: 200}
	srv := httptest.NewServer(http.HandlerFunc(s.handler))
	t.Cleanup(srv.Close)
	var log statusLog
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	auth := func(r *http.Request) { r.SetBasicAuth("qa", "x") }
	if _, _, err := aiManagerAsyncCall(ctx, srv.Client(), srv.URL, auth, []byte(`{}`), 1<<20, log.add); err == nil {
		t.Fatal("want an error at the deadline")
	}
	if got := log.names(); got != "pending,processing,abandoned" {
		t.Errorf("statuses %q, want pending,processing,abandoned", got)
	}
}

func TestAIManagerSyncReplyReportsCompleted(t *testing.T) {
	// An ai-manager without request-reply answers 200 at once: reported as completed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	var log statusLog
	if _, _, err := aiManagerAsyncCall(context.Background(), srv.Client(), srv.URL, func(*http.Request) {}, []byte(`{}`), 1<<20, log.add); err != nil {
		t.Fatal(err)
	}
	if got := log.names(); got != "completed" {
		t.Errorf("statuses %q, want completed", got)
	}
}
