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

// An inbox blocker gets a link that can also answer it; a GAOS that refuses or does not know the
// request gives the read-only link, and an outage gives neither.
func TestMintAnswerLinkAndItsFallback(t *testing.T) {
	var bodies []readOnlyLinkReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b readOnlyLinkReq
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case b.TargetID == "down":
			w.WriteHeader(http.StatusBadGateway)
		case b.Answer && b.TargetID == "old-gaos":
			w.WriteHeader(http.StatusBadRequest) // strict JSON: the field is unknown
			_, _ = w.Write([]byte(`{"error":"bad-json"}`))
		case b.Answer && b.TargetID == "closed":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"not-open"}`))
		case b.Answer:
			_, _ = w.Write([]byte(`{"url":"https://gaos.example.org/app/ro/v1.abc.sig#jawab=KEY","expiresAt":1800000000,"answer":true}`))
		default:
			_, _ = w.Write([]byte(`{"url":"https://gaos.example.org/app/ro/v1.abc.sig","expiresAt":1800000000}`))
		}
	}))
	defer srv.Close()
	s := &Syncer{configured: true, webURL: "https://gaos.example.org/app/",
		cl: &client{base: srv.URL, token: "gaos_test_token_123456789012345678901234", hc: srv.Client(), timeout: 5 * time.Second,
			sleep: func(context.Context, time.Duration) error { return nil }}}

	u, err := s.MintAnswerLink(context.Background(), "p-6", "qa-blocked-job-1", 168)
	if err != nil || u != "https://gaos.example.org/app/ro/v1.abc.sig#jawab=KEY" {
		t.Fatalf("answer link = %q, %v", u, err)
	}
	if len(bodies) != 1 || !bodies[0].Answer || bodies[0].Kind != "inbox" || bodies[0].TTLHours != 168 {
		t.Fatalf("the request was %+v; want one inbox request with answer", bodies)
	}
	for _, id := range []string{"old-gaos", "closed"} {
		bodies = nil
		u, err := s.MintAnswerLink(context.Background(), "p-6", id, 168)
		if err != nil || u != "https://gaos.example.org/app/ro/v1.abc.sig" {
			t.Errorf("%s: link = %q, %v; want the read-only link", id, u, err)
		}
		if len(bodies) != 2 || !bodies[0].Answer || bodies[1].Answer {
			t.Errorf("%s: requests %+v; want one with answer, then one without", id, bodies)
		}
	}
	if u, err := s.MintAnswerLink(context.Background(), "p-6", "down", 168); err == nil || u != "" {
		t.Errorf("an outage gave %q, %v; want no link and the failure", u, err)
	}
	// The read-only request never carries the field, so an older GAOS keeps accepting it.
	raw, _ := json.Marshal(readOnlyLinkReq{Kind: "defect", TargetID: "c-1", TTLHours: 24})
	if strings.Contains(string(raw), "answer") {
		t.Errorf("a read-only request carries the answer field: %s", raw)
	}
}
