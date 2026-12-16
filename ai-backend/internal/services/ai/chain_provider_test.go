package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
)

func TestChainProviderTierPairFallback(t *testing.T) {
	var seen []struct {
		Provider   string `json:"provider"`
		Model      string `json:"model"`
		NoFallback bool   `json:"no_fallback"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Provider   string `json:"provider"`
			Model      string `json:"model"`
			NoFallback bool   `json:"no_fallback"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req)
		switch len(seen) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"weekly limit","error_code":"quota_exhausted"}`))
		case 2:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"pool down"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"hello from step 3","provider":"backup-a","model":"m-3"}`))
		}
	}))
	defer srv.Close()

	st := NewProfileStore(nil, nil, true)
	_, err := st.Save(context.Background(), ProfileInput{
		ID:          "p-chain",
		Name:        "Chain Test",
		GatewayType: ProfileGatewayAIManager,
		BaseURL:     srv.URL,
		AuthType:    ProfileAuthBasic,
		Credentials: ProfileCredentials{LoginID: "u", SecretKey: "s"},
		DefaultTier: TierStandard,
		IsDefault:   true,
		Chain: []FallbackStep{
			{Provider: "pool-a", HeavyModel: "heavy-1", StandardModel: "std-1", FallbackOn: []string{FallbackQuota, FallbackUnavailable}},
			{Provider: "pool-a", HeavyModel: "heavy-2", StandardModel: "std-2", FallbackOn: []string{FallbackQuota, FallbackUnavailable}},
			{Provider: "backup-a", FallbackOn: []string{FallbackQuota, FallbackUnavailable}},
		},
	}, "u1", "admin")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	cp := NewChainProvider(st, "test-caller", 5*time.Second)
	res, err := cp.Chat(context.Background(), []models.Message{{Role: "user", Content: "hi"}}, ChatOpts{})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(seen) != 3 {
		t.Fatalf("attempts = %d, want 3", len(seen))
	}
	if seen[0].Model != "std-1" || seen[1].Model != "std-2" || seen[2].Provider != "backup-a" {
		t.Fatalf("unexpected chain calls: %+v", seen)
	}
	for i, s := range seen {
		if !s.NoFallback {
			t.Fatalf("step %d must send no_fallback=true", i)
		}
	}
	if res.Text != "hello from step 3" || !res.Fallback || res.RequestedProvider != "pool-a" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestProfileStoreSecretExfiltrationGuard(t *testing.T) {
	st := NewProfileStore(nil, nil, true)
	_, err := st.Save(context.Background(), ProfileInput{
		ID:          "p1",
		Name:        "Original",
		BaseURL:     "https://gw-a.example.com",
		AuthType:    ProfileAuthBasic,
		Credentials: ProfileCredentials{LoginID: "u", SecretKey: "secret-1"},
		Chain:       []FallbackStep{{Provider: "p"}},
	}, "u1", "admin")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	// Editing URL with blank credentials must be rejected!
	_, err = st.Save(context.Background(), ProfileInput{
		ID:       "p1",
		Name:     "Hijacked",
		BaseURL:  "https://evil.example.com",
		AuthType: ProfileAuthBasic,
		Chain:    []FallbackStep{{Provider: "p"}},
	}, "u1", "admin")
	if err != ErrSecretRequiredOnURL {
		t.Fatalf("expected ErrSecretRequiredOnURL, got %v", err)
	}
	// Editing name with same URL and blank credentials preserves secret.
	p, err := st.Save(context.Background(), ProfileInput{
		ID:       "p1",
		Name:     "Renamed",
		BaseURL:  "https://gw-a.example.com",
		AuthType: ProfileAuthBasic,
		Chain:    []FallbackStep{{Provider: "p"}},
	}, "u1", "admin")
	if err != nil || !p.HasSecret {
		t.Fatalf("expected secret preserved: p=%+v err=%v", p, err)
	}
	// Cannot delete default profile.
	if err := st.Delete(context.Background(), "p1"); err != ErrCannotDeleteDefault {
		t.Fatalf("expected ErrCannotDeleteDefault, got %v", err)
	}
}

func TestChainProviderExhaustedErrorIncludesAllSteps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Provider string `json:"provider"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(http.StatusTooManyRequests)
		switch req.Provider {
		case "pool-a":
			_, _ = w.Write([]byte(`{"error":"pool-a rate limited","error_code":"quota_exhausted"}`))
		case "pool-b":
			_, _ = w.Write([]byte(`{"error":"pool-b quota exhausted","error_code":"quota_exhausted"}`))
		default:
			_, _ = w.Write([]byte(`{"error":"pool-c weekly limit","error_code":"quota_exhausted"}`))
		}
	}))
	defer srv.Close()

	st := NewProfileStore(nil, nil, true)
	_, err := st.Save(context.Background(), ProfileInput{
		ID:          "p-exhaust",
		Name:        "Primary -> Backup -> Last",
		GatewayType: ProfileGatewayAIManager,
		BaseURL:     srv.URL,
		AuthType:    ProfileAuthNone,
		DefaultTier: TierHeavy,
		IsDefault:   true,
		Chain: []FallbackStep{
			{Provider: "pool-a", HeavyModel: "m-heavy", StandardModel: "m-std"},
			{Provider: "pool-b"},
			{Provider: "pool-c"},
		},
	}, "u1", "admin")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	cp := NewChainProvider(st, "test-caller", 5*time.Second)
	res, err := cp.Chat(context.Background(), []models.Message{{Role: "user", Content: "hi"}}, ChatOpts{})
	if err == nil {
		t.Fatal("expected error when all steps fail")
	}
	msg := err.Error()
	for _, want := range []string{
		`AI profile "Primary -> Backup -> Last" exhausted 3 steps`,
		"[1] pool-a/m-heavy (quota)",
		"pool-a rate limited",
		"[2] pool-b (quota)",
		"pool-b quota exhausted",
		"[3] pool-c (quota)",
		"pool-c weekly limit",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error missing %q:\n%s", want, msg)
		}
	}
	if res.Provider != "pool-c" || !res.Fallback || res.RequestedProvider != "pool-a" {
		t.Errorf("unexpected partial result on error: %+v", res)
	}
}

func TestChainProviderOptsTierOverride(t *testing.T) {
	var seenModels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenModels = append(seenModels, req.Model)
		if len(seenModels) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"quota"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"ok","provider":"p2","model":"std-2"}`))
	}))
	defer srv.Close()

	st := NewProfileStore(nil, nil, true)
	_, err := st.Save(context.Background(), ProfileInput{
		ID:          "p-tier",
		Name:        "Tier Test",
		BaseURL:     srv.URL,
		AuthType:    ProfileAuthNone,
		DefaultTier: TierHeavy,
		IsDefault:   true,
		Chain: []FallbackStep{
			{Provider: "p1", HeavyModel: "heavy-1", StandardModel: "std-1"},
			{Provider: "p2", HeavyModel: "heavy-2", StandardModel: "std-2"},
		},
	}, "u1", "admin")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	cp := NewChainProvider(st, "test", 5*time.Second)
	_, err = cp.Chat(context.Background(), []models.Message{{Role: "user", Content: "translate"}}, ChatOpts{Tier: TierStandard})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(seenModels) != 2 || seenModels[0] != "std-1" || seenModels[1] != "std-2" {
		t.Fatalf("expected standard tier models [std-1 std-2], got %v", seenModels)
	}
}

func TestChainProviderGatewayReader(t *testing.T) {
	var authHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/admin/usage":
			_, _ = w.Write([]byte(`{"period":"2026-12","total_calls":4,"total_errors":1,"vendors":[{"vendor":"antigravity","model":"m1","calls":4}]}`))
		case "/admin/usage/recent":
			_, _ = w.Write([]byte(`[{"TS":"2026-12-16T06:00:00Z","Vendor":"antigravity","Model":"m1","Status":"ok","InputTokens":10,"OutputTokens":5}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := NewProfileStore(nil, nil, true)
	_, err := st.Save(context.Background(), ProfileInput{
		ID:          "p-gw",
		Name:        "GW Test",
		BaseURL:     srv.URL,
		AuthType:    ProfileAuthBearer,
		Credentials: ProfileCredentials{BearerToken: "tok-123"},
		IsDefault:   true,
		Chain:       []FallbackStep{{Provider: "antigravity"}},
	}, "u1", "admin")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	svc := NewServiceWithProvider(NewChainProvider(st, "test", 5*time.Second), 5*time.Second)
	gw := svc.Gateway()
	if gw == nil {
		t.Fatal("Service.Gateway() returned nil for ChainProvider")
	}
	u, err := gw.Usage(context.Background(), "2026-12")
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.TotalCalls != 4 || len(u.Vendors) != 1 {
		t.Fatalf("unexpected usage: %+v", u)
	}
	if authHeader != "Bearer tok-123" {
		t.Fatalf("expected bearer auth, got %q", authHeader)
	}
	recent, err := gw.Recent(context.Background(), 10)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(recent) != 1 || recent[0].Vendor != "antigravity" {
		t.Fatalf("unexpected recent: %+v", recent)
	}
}

func TestClassifyGatewayFailure(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		errorCode string
		msg       string
		want      string
	}{
		{
			name:   "ai-manager wrapper around E2BIG is unavailable not quota",
			status: http.StatusBadGateway,
			msg:    "provider antigravity failed: every antigravity account failed or rate-limited: worker1: start agy: fork/exec /usr/bin/agy: argument list too long",
			want:   FallbackUnavailable,
		},
		{
			name:   "ai-manager wrapper around quota exhausted is quota",
			status: http.StatusBadGateway,
			msg:    "provider claude-ardi failed: every claude-ardi account failed or rate-limited: claude-ardi: quota exhausted, resets in 1m25s",
			want:   FallbackQuota,
		},
		{
			name:      "explicit quota_exhausted code",
			status:    http.StatusBadGateway,
			errorCode: "quota_exhausted",
			msg:       "limit reached",
			want:      FallbackQuota,
		},
		{
			name:   "http 429 is quota",
			status: http.StatusTooManyRequests,
			msg:    "too many requests",
			want:   FallbackQuota,
		},
		{
			name:   "502 connection refused is unavailable",
			status: http.StatusBadGateway,
			msg:    "provider worker failed: dial tcp 10.8.0.9:8123: connection refused",
			want:   FallbackUnavailable,
		},
		{
			name:   "400 bad request does not fallback",
			status: http.StatusBadRequest,
			msg:    "invalid model",
			want:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyGatewayFailure(tc.status, tc.errorCode, tc.msg); got != tc.want {
				t.Fatalf("classifyGatewayFailure(%d, %q, %q) = %q, want %q", tc.status, tc.errorCode, tc.msg, got, tc.want)
			}
		})
	}
}
