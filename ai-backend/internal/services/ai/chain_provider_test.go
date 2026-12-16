package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
