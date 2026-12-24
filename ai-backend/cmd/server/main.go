package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qa-automation/ai-backend/internal/api"
	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/config"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/seed"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
	"github.com/qa-automation/ai-backend/internal/services/conversations"
	"github.com/qa-automation/ai-backend/internal/services/evidence"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
	"github.com/qa-automation/ai-backend/internal/services/learning"
	"github.com/qa-automation/ai-backend/internal/services/objectstore"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
	"github.com/qa-automation/ai-backend/internal/services/skills"
)

func main() {
	// Load configuration from .env file
	cfg := config.LoadConfig()
	// The server's context: the background loops that must stop with it (cancelled after the
	// SIGTERM drain below, or by the process exit).
	serverCtx, stopServer := context.WithCancel(context.Background())
	defer stopServer()

	log.Println("📦 QA Automation Backend")
	log.Printf("   Port: %d", cfg.Backend.Port)
	log.Printf("   Database: %s", cfg.Backend.Database.Host)

	// Check for database connection - make optional for deployment without DB
	var database *db.DB
	var learningService *learning.Service
	var skillsService *skills.Service

	// Try to initialize database if credentials are available
	dbURL := cfg.GetDatabaseURL()
	// Check both ConnectionString (from DATABASE_URL env var) and Host (from config)
	if dbURL != "" || cfg.Backend.Database.Host != "" {
		var err error
		database, err = db.NewConnection(cfg)
		if err != nil {
			log.Printf("⚠️  Database connection failed: %v", err)
			log.Printf("   Running without database (limited functionality)")
		} else {
			defer database.Close()
			log.Println("   Database: Connected ✓")
		}
	} else {
		log.Println("   Database: Not configured (running in standalone mode)")
	}

	// CONFIGURATION_AND_SECRETS.md 4.5: values saved in the dashboard (sealed under QATOOL_CONFIG_KEY)
	// are set over the deploy env, then the config is read again. Everything below, including the
	// AI client, repopool's env reads and the redaction lists, sees the result. Only key names are logged.
	configStore := &configstore.Store{DB: database}
	bootState := configstore.Boot(context.Background(), configStore)
	config.ClearCache()
	cfg = config.LoadConfig()

	// Single-gate ("1 pintu") AI Profile store: every AI call resolves the active default profile live.
	var sqlDB *sql.DB
	if database != nil {
		sqlDB = database.SQL
	}
	allowPrivateAI := strings.EqualFold(strings.TrimSpace(os.Getenv("AI_ALLOW_PRIVATE_URLS")), "true") ||
		strings.TrimSpace(os.Getenv("AI_ALLOW_PRIVATE_URLS")) == "" // WireGuard LAN gateway by default on private deployments
	profileStore := ai.NewProfileStore(sqlDB, configStore.Key, allowPrivateAI)
	legacyCreds := ai.ProfileCredentials{
		LoginID:   cfg.Backend.AI.ManagerLoginID,
		SecretKey: cfg.Backend.AI.ManagerSecretKey,
	}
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
			Chain: ai.EnvDefaultChain(legacyProv, cfg.Backend.AI.ManagerModel, cfg.Backend.AI.ManagerFallbackProviders),
		}, legacyCreds)
	}
	if seedPath := strings.TrimSpace(os.Getenv("AI_PROFILES_SEED_FILE")); seedPath != "" {
		if n, err := profileStore.SeedFromFile(context.Background(), seedPath, cfg.Backend.AI.ManagerURL, legacyCreds); err != nil {
			log.Printf("Warning: AI profiles boot seed (%s): %v", seedPath, err)
		} else if n > 0 {
			log.Printf("   AI Profiles: seeded %d profiles from %s", n, seedPath)
		}
	}
	aiTimeout := time.Duration(cfg.Backend.AI.TimeoutSeconds) * time.Second
	if aiTimeout <= 0 {
		aiTimeout = 180 * time.Second
	}
	aiService := ai.NewServiceWithProvider(ai.NewChainProvider(profileStore, "qa-automation", aiTimeout), aiTimeout)
	if database != nil {
		// Initialize DB-backed services (MySQL-backed *db.DB wrapper).
		aiService.SetRecorder(&ai.SQLRecorder{DB: database.SQL})
		learningService = learning.NewService(database)
		skillsService = skills.NewService(database, aiService)

		// Ensure built-in skills exist
		ctx := context.Background()
		if err := skillsService.EnsureBuiltinSkills(ctx); err != nil {
			log.Printf("Warning: Failed to ensure builtin skills: %v", err)
		}
	}

	// Initialize router with possibly nil database
	router := api.NewRouter(database, aiService, learningService, skillsService)
	// The AI switch of the Configuration page. Off until someone turns it on; no database = off.
	aiService.SetGate(router.AIEnabled)
	log.Printf("   AI: enabled=%v (Configuration page switch)", router.AIEnabled())
	router.SetConfigStore(configStore, bootState)
	router.SetProfileStore(profileStore)
	// POST /api/admin/restart wakes the shutdown path below (buffered, never blocks the handler).
	restartCh := make(chan struct{}, 1)
	router.SetRestartHook(func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
	})

	// Playwright jobs run in playwright-executor (systemd service on app-host).
	// Without PLAYWRIGHT_EXECUTOR_URL, case_run jobs fail fast (no executor).
	if err := cfg.Backend.Executor.Check(); err != nil {
		log.Fatalf("config: %v", err)
	}
	router.SetExecutorEnvPrefix(cfg.Backend.Executor.EnvPrefix)
	exe := executor.New(executor.Config{URL: cfg.Backend.Executor.URL, Token: cfg.Backend.Executor.Token})
	if exe != nil {
		router.SetExecutor(exe, time.Duration(cfg.Backend.Executor.TimeoutMinutes)*time.Minute)
	}
	workerStore := executor.NewWorkerStore(sqlDB, configStore.Key)
	workerPool := executor.NewPool(workerStore, exe, cfg.Backend.Executor.URL)
	router.SetWorkerPool(workerPool)

	// Local .webm video evidence store (no MinIO required; max 3 latest/case, 7-day auto-delete).
	var evSecret []byte
	if cfg.Backend.Evidence.TokenSecret != "" {
		evSecret = []byte(cfg.Backend.Evidence.TokenSecret)
	} else if s := strings.TrimSpace(os.Getenv("QATOOL_CONFIG_KEY")); s != "" {
		evSecret = []byte(s)
	}
	if evStore, err := evidence.New(sqlDB, evidence.Config{
		Dir:           cfg.Backend.Evidence.Dir,
		RetentionDays: cfg.Backend.Evidence.RetentionDays,
		MaxPerCase:    cfg.Backend.Evidence.MaxPerCase,
		TokenTTL:      time.Duration(cfg.Backend.Evidence.TokenTTLMinutes) * time.Minute,
		SigningSecret: evSecret,
	}); err != nil {
		log.Printf("Warning: evidence store disabled: %v", err)
	} else if evStore != nil {
		router.SetEvidenceStore(evStore)
		if n, err := evStore.SweepExpired(context.Background()); err == nil && n > 0 {
			log.Printf("   Evidence: swept %d expired video(s) on boot", n)
		}
		go func() {
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for range t.C {
				if n, err := evStore.SweepExpired(context.Background()); err == nil && n > 0 {
					log.Printf("   Evidence: swept %d expired video(s)", n)
				}
			}
		}()
		log.Printf("   Evidence: local .webm store at %s (max %d/case, %dd retention)", cfg.Backend.Evidence.Dir, cfg.Backend.Evidence.MaxPerCase, cfg.Backend.Evidence.RetentionDays)
	}
	router.SetSettings(api.SettingsInfo{
		AIProvider:      cfg.Backend.AI.Provider,
		ManagerURL:      cfg.Backend.AI.ManagerURL,
		ManagerProvider: cfg.Backend.AI.ManagerProvider,
		ManagerModel:    cfg.Backend.AI.ManagerModel,
		NoFallback:      cfg.Backend.AI.ManagerNoFallback,
		TimeoutSeconds:  cfg.Backend.AI.TimeoutSeconds,
		ExecutorURL:     cfg.Backend.Executor.URL,
	})
	// MONOREPO_AND_GIT_HOSTS.md: self-hosted git hosts besides GitHub (repo URL validation and git auth).
	gitHosts, badHosts := repopool.ParseGitHosts(cfg.Backend.Products.GitHosts)
	repopool.SetGitHosts(gitHosts)
	if len(badHosts) > 0 {
		log.Printf("   QA_GIT_HOSTS: ignored %d entries that are not plain hostnames", len(badHosts))
	}
	for _, h := range gitHosts {
		state := "no token (anonymous)"
		if os.Getenv(repopool.TokenEnvName(h)) != "" {
			state = "token set"
		}
		log.Printf("   Git host %s allowed: %s=%s", h, repopool.TokenEnvName(h), state)
		// GITLAB_MERGE_REQUESTS.md §3.1: the write token for spec merge requests (never its value).
		wstate := "unset"
		if os.Getenv(repopool.WriteTokenEnvName(h)) != "" {
			wstate = "token set"
		}
		log.Printf("   Git host %s write: %s=%s", h, repopool.WriteTokenEnvName(h), wstate)
	}
	pool := repopool.New(cfg.Backend.Products.PoolDir)
	if pool != nil {
		if spec := cfg.Backend.Products.PoolOwner; spec != "" && !pool.SetOwner(spec) {
			log.Printf("   REPO_POOL_OWNER is invalid (want uid:gid); ownership left alone")
		}
		for _, o := range strings.Split(cfg.Backend.Products.AllowedOwners, ",") {
			if o = strings.ToLower(strings.TrimSpace(o)); o != "" {
				pool.AllowedOwners = append(pool.AllowedOwners, o)
			}
		}
	}
	router.SetRepoPool(pool)
	router.StartProductVerifier(context.Background(), time.Duration(cfg.Backend.Products.VerifyIntervalMinutes)*time.Minute)
	router.SetCaseAutomation(api.CaseAutomationConfig{
		PoolHostDir: cfg.Backend.Products.PoolHostDir,
		Secrets: append([]string{os.Getenv("GH_TOKEN"), os.Getenv(configstore.EnvKey), cfg.Backend.GAOS.APIToken, cfg.Backend.GAOS.InboundToken, cfg.Backend.GAOS.ResultsToken,
			cfg.Backend.Executor.Token, cfg.Backend.AI.ManagerSecretKey,
			cfg.Backend.ObjectStore.AccessKey, cfg.Backend.ObjectStore.SecretKey}, repopool.TokenValues()...),
	})
	// AI_CONVERSATIONS.md: every exchange through ai.Service is stored per job / sync / call, screened
	// with the case-automation secrets plus the other server secrets.
	if database != nil && aiService != nil {
		aiService.SetConversationStore(&conversations.Store{DB: database, Screen: conversations.NewScreen(append([]string{
			os.Getenv("GH_TOKEN"), os.Getenv(configstore.EnvKey), cfg.Backend.GAOS.APIToken, cfg.Backend.GAOS.InboundToken, cfg.Backend.GAOS.ResultsToken,
			cfg.Backend.Executor.Token, cfg.Backend.AI.ManagerSecretKey, cfg.Backend.ObjectStore.AccessKey, cfg.Backend.ObjectStore.SecretKey,
			os.Getenv("DB_PASSWORD"), os.Getenv("ADMIN_PASSWORD"), os.Getenv("AI_SERVICE_PASSWORD"),
			os.Getenv("RESULTS_INGEST_TOKEN"), os.Getenv("PLAYWRIGHT_EXECUTOR_TOKEN")}, repopool.TokenValues()...)...)})
	}
	router.FailOrphanedJobs(context.Background())
	// Product knowledge base: sync of the automation repo's docs/ catalog (PRODUCT_KNOWLEDGE_SYNC.md).
	if syncer := knowledge.NewSyncer(database, pool, aiService); syncer != nil {
		router.SetKnowledge(syncer)
		// Module checklist export cache (MODULE_CHECKLIST_EXPORT.md). Unset or invalid config leaves it
		// off (the endpoint answers 503); the connection is lazy, so a MinIO outage never stops startup.
		// Only values of the interface type are assigned after the error check: no typed nil.
		if store, err := objectstore.New(cfg.Backend.ObjectStore); err != nil {
			if cfg.Backend.ObjectStore.Configured() {
				log.Printf("   object storage: not configured (invalid settings: %v)", err)
			} else {
				log.Printf("   object storage: not configured")
			}
		} else {
			router.SetExportCache(knowledge.NewExportCache(syncer, store, cfg.Backend.ObjectStore.KeyNamespace, cfg.Backend.ObjectStore.Timeout()))
			log.Printf("   object storage: configured")
		}
		// GAOS integration (GAOS_INTEGRATION.md): push flagged products' test cases after each sync.
		// The hooks are set before the scheduler starts. Unset URL/token = never sends.
		if database != nil {
			gaos := gaossync.New(database, cfg.Backend.GAOS.APIURL, cfg.Backend.GAOS.APIToken)
			gaos.SetWebURL(cfg.Backend.GAOS.WebURL)
			router.SetGAOS(gaos)
			gaos.SetSpecReader(router.SpecReader()) // QA_DEFECT_TRIAGE.md: operation names of a defect's spec
			router.SetOnResultsStored(gaos.Trigger) // a stored run is pushed like a synced catalog
			syncer.OnSucceeded, syncer.OnUnchanged = gaos.Trigger, gaos.Retry
			log.Printf("   GAOS integration: configured=%v", gaos.Configured())
			// Durable delivery: a push owed (the outbox marker in product_settings) survives a restart
			// and a GAOS outage; the sweeper re-sends it (GAOS_INTEGRATION.md, "Durable delivery").
			gaos.StartSweeper(serverCtx, time.Minute)
			if tok := cfg.Backend.GAOS.InboundToken; tok != "" {
				if len(tok) < 37 || !strings.HasPrefix(tok, "gaos_") || tok == cfg.Backend.GAOS.APIToken {
					log.Printf("   GAOS inbound: GAOS_INBOUND_TOKEN is invalid (needs gaos_ prefix, 37+ chars, differ from GAOS_API_TOKEN); disabled")
				} else {
					router.SetGAOSInboundToken(tok)
				}
			}
			log.Printf("   GAOS inbound: enabled=%v", router.GAOSInboundEnabled())
			if tok := cfg.Backend.GAOS.ResultsToken; tok != "" {
				if len(tok) < 32 || tok == cfg.Backend.GAOS.APIToken || tok == cfg.Backend.GAOS.InboundToken {
					log.Printf("   Results ingest: RESULTS_INGEST_TOKEN is invalid (32+ chars, differ from the GAOS tokens); disabled")
				} else {
					router.SetResultsIngestToken(tok)
				}
			}
			log.Printf("   Results ingest: enabled=%v", router.ResultsIngestEnabled())
		}
		// Knowledge translation EN -> ID (KNOWLEDGE_TRANSLATION.md): a background run after each sync, only
		// for new or changed text. An empty AI_TRANSLATION_MODEL disables it (status endpoint still answers).
		if database != nil {
			tr := knowledge.NewTranslator(serverCtx, syncer, aiService, knowledge.TranslatorConfig{
				Model: cfg.Backend.AI.TranslationModel, Concurrency: cfg.Backend.AI.TranslateConcurrency, Pause: time.Second})
			router.SetTranslator(tr)
			syncer.SetDraftTranslator(tr)   // a draft typed in Indonesian is converted to English on save
			syncer.OnTextSaved = tr.Trigger // KNOWLEDGE_AUTHORING.md: EN->ID right after a save
			if aiService != nil {
				syncer.SetComposer(aiService) // the AI story composer (KNOWLEDGE_AUTHORING.md), default model of the pinned upstream
			}
			// Draft write-back (KNOWLEDGE_TRANSLATION.md step 8): after a sync, the drafts of a merged (or
			// closed) publication PR are reconciled first, then translation is queued. The hook returns at once.
			var prs knowledge.PRChecker
			if pool != nil {
				prs = pool
				syncer.PRs = pool // an edit of a draft held by a pull request asks for its state first
			}
			prev := syncer.OnSucceeded
			syncer.OnSucceeded = func(pid int) {
				if prev != nil {
					prev(pid)
				}
				go func() {
					syncer.ReconcilePublications(serverCtx, pid, prs)
					tr.Trigger(pid)
				}()
			}
			// Closing a pull request moves no commit, so an unchanged sync settles publications too.
			prevSame := syncer.OnUnchanged
			syncer.OnUnchanged = func(pid int) {
				if prevSame != nil {
					prevSame(pid)
				}
				go syncer.ReconcilePublications(serverCtx, pid, prs)
			}
			syncer.FailOrphanedTranslationRuns(context.Background())
			go tr.ConvertPending(serverCtx)
			log.Printf("   Knowledge translation: enabled=%v model=%q", tr.Enabled(), tr.Model())
		}
		syncer.FailOrphanedSyncs(context.Background())
		if err := syncer.FailOrphanedCatalogEdits(context.Background()); err != nil { // CATALOG_EDITING.md: catalog_edit jobs are not resumed
			log.Printf("knowledge: failing orphaned catalog edits: %v", err)
		}
		syncer.StartScheduler(context.Background(), time.Duration(cfg.Backend.Products.KnowledgeSyncIntervalMinutes)*time.Minute)
	}
	router.ResumeCaseApprovals(context.Background())  // an open approval survives a restart (CASE_AUTOMATION.md)
	router.ResumeOrphanedJobs(context.Background())   // other case_run/case_create jobs are retried (max 2), not failed
	router.StartEpicDriver(serverCtx, 0)              // EPIC_AUTOMATION.md: works through running epic batches (after the resume steps)
	router.ResumeProposals(context.Background())      // LEARNING_LOOP.md: policy proposals left by the previous process
	router.ResumeDraftPublishes(context.Background()) // KNOWLEDGE_TRANSLATION.md: drafts_publish jobs left by the previous process
	router.StartLearningLoop(serverCtx, 0)            // LEARNING_LOOP.md: harvest findings, reconcile, poll learned-policy PRs

	// Wire authentication when the database is connected. Without a DB we have
	// no users table; the app stays open (current pre-auth behaviour) and logs
	// a warning so it's obvious in journalctl.
	if database != nil {
		seedCount, err := seed.SeedUsers(context.Background(), database.SQL, seed.Options{
			Neo4jURI:        os.Getenv("TASKMGR_NEO4J_URI"),
			Neo4jUser:       os.Getenv("TASKMGR_NEO4J_USERNAME"),
			Neo4jPassword:   os.Getenv("TASKMGR_NEO4J_PASSWORD"),
			Neo4jDatabase:   getEnv("TASKMGR_NEO4J_DATABASE", "neo4j"),
			AdminUsername:   os.Getenv("ADMIN_USERNAME"),
			AdminPassword:   os.Getenv("ADMIN_PASSWORD"),
			ServiceUsername: os.Getenv("AI_SERVICE_USERNAME"),
			ServicePassword: os.Getenv("AI_SERVICE_PASSWORD"),
		})
		if err != nil {
			log.Printf("⚠️  seed failed: %v", err)
		} else {
			log.Printf("🔐 Auth: %d users present in `users` table", seedCount)
		}

		cookieName := getEnv("SESSION_COOKIE_NAME", "qa_session")
		ttlHours := getEnvInt("SESSION_TTL_HOURS", 12)
		secureCookie := getEnvBool("SESSION_COOKIE_SECURE", false)

		authHandlers := &api.AuthHandlers{
			DB:         database.SQL,
			CookieName: cookieName,
			SessionTTL: time.Duration(ttlHours) * time.Hour,
			Secure:     secureCookie,
		}
		requireAuth := auth.Require(auth.Config{
			DB:         database.SQL,
			CookieName: cookieName,
		})
		router.SetAuth(authHandlers, requireAuth, getEnv("DASHBOARD_ORIGIN", "http://localhost:6173"))
		log.Printf("🔐 Auth: enabled (cookie=%s, ttl=%dh)", cookieName, ttlHours)
	} else {
		log.Println("⚠️  Auth: disabled (no database — backend is OPEN)")
	}

	// Get server address - use PORT env var if available (Cloud Run standard)
	port := cfg.Backend.Port
	if envPort := os.Getenv("PORT"); envPort != "" {
		fmt.Sscanf(envPort, "%d", &port)
	}
	addr := fmt.Sprintf("%s:%d", cfg.Backend.Host, port)

	// Start server
	log.Printf("🚀 Server starting on %s...", addr)
	srv := &http.Server{Addr: addr, Handler: router}
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	restarting := false
	select {
	case err := <-serveErr:
		log.Fatal(err)
	case <-sigCtx.Done():
	case <-restartCh:
		// CONFIGURATION_AND_SECRETS.md 6.3: same drain as SIGTERM, then main returns (exit 0) and
		// Docker's restart policy starts the process again; the overlay applies the saved values.
		restarting = true
		log.Printf("restart requested from the dashboard: draining, then exiting so the container restarts")
	}
	// Graceful drain: refuse new case jobs, let in-flight HTTP finish (at most DrainTimeout).
	// Running case jobs are not awaited: the next start retries them (ResumeOrphanedJobs).
	log.Printf("shutting down: draining in-flight requests (max %s)", api.DrainTimeout)
	router.BeginDrain()
	shutCtx, cancel := context.WithTimeout(context.Background(), api.DrainTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	stopServer()
	if restarting {
		log.Printf("exiting for the requested restart")
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func getEnvBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	switch v {
	case "1", "true", "TRUE", "True":
		return true
	case "0", "false", "FALSE", "False":
		return false
	}
	return fallback
}
