// Command verifyai is a smoke test for the configured AI provider.
//
// It loads the same configuration as the server (env / .env / config.yaml),
// prints the provider health and sends one tiny chat request.
//
//	go run ./cmd/verifyai            # uses AI_PROVIDER (default ai-manager)
//	go run ./cmd/verifyai "ping"     # custom prompt
//
// Exit code 0 = reply received, 1 = failure. Credentials are never printed.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/qa-automation/ai-backend/internal/config"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

func main() {
	_ = godotenv.Load()
	cfg := config.LoadConfig()

	var database *db.DB
	var sqlDB *sql.DB
	if cfg.GetDatabaseURL() != "" || cfg.Backend.Database.Host != "" {
		if d, err := db.NewConnection(cfg); err == nil {
			defer d.Close()
			database = d
			sqlDB = d.SQL
		}
	}
	var cfgKey *configstore.Key
	if rawKey := strings.TrimSpace(os.Getenv(configstore.EnvKey)); rawKey != "" {
		if k, err := configstore.LoadKey(rawKey); err == nil {
			cfgKey = k
		}
	}

	allowPrivate := strings.EqualFold(strings.TrimSpace(os.Getenv("AI_ALLOW_PRIVATE_URLS")), "true") ||
		strings.TrimSpace(os.Getenv("AI_ALLOW_PRIVATE_URLS")) == ""
	profileStore := ai.NewProfileStore(sqlDB, cfgKey, allowPrivate)
	if cfg.Backend.AI.ManagerURL != "" {
		legacyProv := cfg.Backend.AI.ManagerProvider
		if legacyProv == "" {
			legacyProv = "claude"
		}
		profileStore.SetBootFallback(ai.Profile{
			ID:          "env-default",
			Name:        "Environment Default",
			GatewayType: ai.ProfileGatewayAIManager,
			BaseURL:     strings.TrimRight(cfg.Backend.AI.ManagerURL, "/"),
			AuthType:    ai.ProfileAuthBasic,
			DefaultTier: ai.TierHeavy,
			Chain: []ai.FallbackStep{{
				Provider:   legacyProv,
				HeavyModel: cfg.Backend.AI.ManagerModel,
				FallbackOn: []string{ai.FallbackQuota, ai.FallbackUnavailable},
			}},
		}, ai.ProfileCredentials{
			LoginID:   cfg.Backend.AI.ManagerLoginID,
			SecretKey: cfg.Backend.AI.ManagerSecretKey,
		})
	}
	aiTimeout := time.Duration(cfg.Backend.AI.TimeoutSeconds) * time.Second
	if aiTimeout <= 0 {
		aiTimeout = 180 * time.Second
	}
	var svc *ai.Service
	if cfg.Backend.AI.Provider == ai.ProviderMiniMax {
		svc = ai.NewFromConfig(cfg.Backend.AI)
	} else {
		svc = ai.NewServiceWithProvider(ai.NewChainProvider(profileStore, "qa-verifyai", aiTimeout), aiTimeout)
	}

	fmt.Printf("provider:   %s\n", svc.ProviderName())
	fmt.Printf("upstream:   %s\n", svc.Upstream())
	if database != nil {
		fmt.Printf("profiles:   db-backed\n")
	} else {
		fmt.Printf("profiles:   env-fallback\n")
	}
	fmt.Printf("configured: %v\n", svc.Configured())
	fmt.Printf("health:     %s\n", svc.Health(context.Background()))
	if !svc.Configured() {
		os.Exit(1)
	}

	prompt := "Reply with exactly one word: pong"
	if len(os.Args) > 1 {
		prompt = strings.Join(os.Args[1:], " ")
	}
	start := time.Now()
	text, err := svc.Chat(prompt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "chat failed after %s: %v\n", time.Since(start).Round(time.Millisecond), err)
		os.Exit(1)
	}
	u := svc.LastUsage()
	fmt.Printf("answered by %s/%s in %s (fallback=%v in=%d out=%d cost=$%.6f)\n",
		u.Provider, u.Model, time.Since(start).Round(time.Millisecond), u.Fallback, u.InputTokens, u.OutputTokens, u.CostUSD)
	fmt.Println("reply:", strings.TrimSpace(text))
}
