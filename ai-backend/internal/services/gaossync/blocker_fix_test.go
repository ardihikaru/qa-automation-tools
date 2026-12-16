package gaossync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qa-automation/ai-backend/internal/testdb"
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

func TestLoadGAOSProduct(t *testing.T) {
	d := testdb.New(t)
	if _, err := d.Exec(context.Background(),
		`INSERT INTO products (id, name, repo_url, staging_url, root_dir, branch) VALUES (3, 'SUT', 'https://example.org/r', 'https://stag.example.org', 'r', 'main')`); err != nil {
		t.Fatalf("insert product: %v", err)
	}
	if _, err := d.Exec(context.Background(),
		`INSERT INTO product_settings (product_id, gaos_integrated, gaos_product_id) VALUES (3, 1, 'p-6')`); err != nil {
		t.Fatalf("insert settings: %v", err)
	}
	s := &Syncer{
		db:         d,
		configured: true,
		cl:         &client{base: "http://127.0.0.1:1", token: "tok", hc: newHTTPClient(), timeout: time.Second, sleep: sleepCtx},
	}
	pid, err := s.ProductGAOSID(context.Background(), 3)
	if err != nil || pid != "p-6" {
		t.Fatalf("ProductGAOSID(3) = %q, %v; want p-6, nil", pid, err)
	}
	if _, err := s.ProductGAOSID(context.Background(), 999); !errors.Is(err, ErrNotIntegrated) {
		t.Fatalf("ProductGAOSID(999) err = %v, want ErrNotIntegrated", err)
	}
}

func TestClipInboxRunesCaps(t *testing.T) {
	long := strings.Repeat("é", 600)
	got := clipInboxRunes(long, gaosInboxQuestionMax)
	if n := utf8.RuneCountInString(got); n != gaosInboxQuestionMax {
		t.Fatalf("clipInboxRunes rune count = %d, want %d", n, gaosInboxQuestionMax)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", got[len(got)-6:])
	}
	longTitle := clipInboxRunes(strings.Repeat("T", 200), gaosInboxTitleMax)
	if n := utf8.RuneCountInString(longTitle); n != gaosInboxTitleMax {
		t.Fatalf("title rune count = %d, want %d", n, gaosInboxTitleMax)
	}
	longCtx := clipInboxRunes(strings.Repeat("C", 6000), gaosInboxContextMax)
	if n := utf8.RuneCountInString(longCtx); n != gaosInboxContextMax || n > 4000 {
		t.Fatalf("context rune count = %d, want %d (<= 4000)", n, gaosInboxContextMax)
	}
}
