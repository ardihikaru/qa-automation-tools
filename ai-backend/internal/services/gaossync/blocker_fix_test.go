package gaossync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMintReadOnlyLinkSuccessAndFallback(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody readOnlyLinkReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		if gotBody.TargetID == "old-gaos" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"url":"https://gaos.example.org/app/ro/v1.abc.sig","expiresAt":1800000000}`))
	}))
	defer srv.Close()

	s := &Syncer{
		configured: true,
		webURL:     "https://gaos.example.org/app/",
		cl: &client{
			base:    srv.URL,
			token:   "gaos_test_token_123456789012345678901234",
			hc:      srv.Client(),
			timeout: 5 * time.Second,
			sleep:   sleepCtx,
		},
	}

	u, err := s.MintReadOnlyLink(context.Background(), "p-6", "inbox", "qa-blocked-job-1", 168)
	if err != nil {
		t.Fatalf("MintReadOnlyLink: %v", err)
	}
	if u != "https://gaos.example.org/app/ro/v1.abc.sig" {
		t.Fatalf("url = %q", u)
	}
	if gotPath != "/products/p-6/readonly-links" || !strings.HasPrefix(gotAuth, "Bearer gaos_test_token") {
		t.Fatalf("unexpected request: path=%q auth=%q", gotPath, gotAuth)
	}
	if gotBody.Kind != "inbox" || gotBody.TargetID != "qa-blocked-job-1" || gotBody.TTLHours != 168 {
		t.Fatalf("unexpected body: %+v", gotBody)
	}

	// Older GAOS returning 404 degrades gracefully to empty string (no error).
	u2, err := s.MintReadOnlyLink(context.Background(), "p-6", "inbox", "old-gaos", 24)
	if err != nil || u2 != "" {
		t.Fatalf("expected graceful empty fallback on 404, got u=%q err=%v", u2, err)
	}
}
