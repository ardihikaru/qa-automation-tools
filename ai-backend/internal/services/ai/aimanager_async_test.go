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
// then the result endpoint answers 202 for `pending` polls and finally
// finalStatus/finalBody.
type asyncServer struct {
	t           *testing.T
	pending     int
	finalStatus int
	finalBody   string

	mu     sync.Mutex
	id     string // X-Request-ID seen on the submit
	polls  int    // result polls received
	posted int    // submits received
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
	case r.Method == http.MethodGet && r.URL.Path == "/v1/requests/"+s.id+"/result":
		// Poll: 202 while pending, then the final reply.
		s.polls++
		if s.polls <= s.pending {
			w.WriteHeader(http.StatusAccepted)
			return
		}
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
	// One submit, then polls until the third answered 200.
	if s.posted != 1 || s.polls != 3 {
		t.Errorf("posted=%d polls=%d, want 1 and 3", s.posted, s.polls)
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
