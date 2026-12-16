# services/ai

## Overview

Package `ai` is ai-backend's single LLM facade. `Service` sends every chat call
through a `ChatProvider`. In production, `cmd/server` and `cmd/verifyai` wire the
single-gate ("1 pintu") `ChainProvider` backed by `ProfileStore` (`ai_profiles`
in MySQL, with `AI_MANAGER_*` env as `env-default` boot fallback). Each profile
targets an `ai-manager` gateway and executes an ordered tier-pair fallback chain
(`heavy_model` / `standard_model`) with `no_fallback=true` on every step.
The MiniMax provider (`AI_PROVIDER=minimax`) is **dormant**: it stays in the code,
but enabling it requires the owner's explicit approval.
The package also provides `GatewayReader` (`Usage`, `Recent` for `/api/cost/gateway`),
QA-specific helpers (issue classification, fix suggestions, skill generation),
and a placeholder embedding generator.

## Interface

- `provider.go:ChatProvider` - interface with `Name()`, `Configured()`,
  `Chat(ctx, []models.Message, ChatOpts) (ChatResult, error)`, `Health(ctx) string`, `Upstream() string`.
- `conversation.go` (AI_CONVERSATIONS.md): `ConvRef{Kind job|sync|call|translation, Ref, ProductID, Title}`, `Exchange`, `ConversationStore`; `Service.SetConversationStore`. After the provider returns, `ChatMessages` hands every call (sent messages, reply or error, provider, model) to the store with its own 5 s deadline inside `recover()`; a call without `ChatOpts.Conversation` gets its own `call-<nanos>-<hex>` conversation. The store can never change the call's result. `models.Message.Kind` labels a message for the store and is `json:"-"`: providers never send it (`TestKindIsNotSentToProviders`).
- `provider.go:ChatOpts` (`Temperature`, `MaxTokens`, `Model`, `Tier`, `Feature`, `Caller`, `Conversation`; zero = provider default). `Tier` (`heavy` or `standard`) selects the model slot across every step of the active `ChainProvider` profile; `Model` overrides step 0 only.
- `profiles.go:ProfileStore` (`List`, `GetWithCredentials`, `Save`, `SetDefault`, `Delete`, `SetBootFallback`, `SeedFromFile`, `StorageEnabled`, `AllowPrivateURLs`), `Profile`, `ProfileInput`, `FallbackStep` (`ModelForTier`, `ShouldFallback`), `ValidateGatewayURL`. Credentials are AES-256-GCM sealed with `configstore.Key` (scope `ai_profile`, AAD = profile ID) and never returned by API list/save responses.
- `chain_provider.go:ChainProvider` (`NewChainProvider`, `ActiveProfile`, `Chat`, `Health`, `Upstream`, `Usage`, `Recent`) and `ProbeProfile` (read-only `GET /v1/providers` connectivity check).
- `gateway.go:GatewayReader` (`Usage`, `Recent`), `Service.Gateway()`, `ParseGatewayCalls`. Implemented by both `*ChainProvider` and legacy `*aiManagerProvider`.
  and `provider.go:ChatResult` (`Text`, `Provider`, `Model`, `InputTokens`,
  `OutputTokens`, `CostUSD`).
- `provider.go:ProviderAIManager` (`"ai-manager"`), `provider.go:ProviderMiniMax` (`"minimax"`).
- `aimanager.go:AIManagerConfig` (`URL`, `LoginID`, `SecretKey`, `Provider`,
  `Model`, `Caller`, `Timeout`, `NoFallback`) and `aimanager.go:NewAIManagerProvider(cfg) ChatProvider`.
- `minimax.go:ChatRequest` / `minimax.go:ChatResponse` - exported
  OpenAI-compatible wire types. The provider itself (`minimaxProvider`,
  `newMiniMaxProvider`) is unexported.
- `aiService.go:Service` - exported fields `APIKey`, `BaseURL`, `Model`,
  `ChatEndpoint` (MiniMax legacy) and methods `ProviderName`, `Configured`,
  `Health`, `LastUsage`, `Chat(prompt)`, `ChatFeature(prompt, feature)`, `ChatMessages(ctx, msgs, opts)`, `SetRecorder`,
  `GenerateEmbedding`, `GenerateEmbeddingBase64`, `ClassifyIssue`,
  `GenerateSuggestion`, `GenerateSkill`, `EstimateCost`.
- Constructors: `aiService.go:NewFromConfig(config.AIConfig)` (selects the
  provider), `aiService.go:NewServiceWithProvider(p, timeout)`, and legacy
  MiniMax-only `aiService.go:NewService` / `aiService.go:NewServiceWithConfig`.
- `aiService.go:EmbeddingRequest` / `aiService.go:EmbeddingResponse` types.

## Invariants
- **Single-gate profile chain (`ChainProvider`).** Every `Chat` call loads the current default profile live from `ProfileStore` (no restart required when switching defaults), resolves `opts.Tier` (or `profile.DefaultTier`) to `step.ModelForTier(tier)` (with `opts.Model` overriding step 0 only), and calls `POST {base_url}/v1/chat` with `no_fallback: true`. On `quota` (HTTP 429 / quota/weekly-limit/rate-limit) or `unavailable` (HTTP 5xx / transport error), if the step's `fallback_on` permits it, `ChainProvider` advances to the next step and sets `ChatResult.Fallback = true` and `RequestedProvider = chain[0].Provider`. If all steps fail, it returns a combined error naming the profile and every attempted step's failure reason, plus partial `ChatResult` attribution for `ai_call_log`.
- **Profile security guards (`ProfileStore`).** Changing `base_url` or `auth_type` on an existing profile requires entering fresh credentials (`ErrSecretRequiredOnURL`) to prevent secret exfiltration; the active default profile cannot be deleted (`ErrCannotDeleteDefault`); HTTP clients block redirects and validate resolved IPs at dial time against link-local/metadata/unspecified ranges (and private/loopback unless `allowPrivate` is true).
- **Legacy pinned upstream (`aiManagerProvider`).** Used by `NewFromConfig` (tests/standalone). Sends `no_fallback` and rejects replies with `fallback: true` or a mismatched provider.
- `ClassifyIssue` never fails because of the AI: a chat error falls through to the keyword heuristic.

- `aiService.go:NewFromConfig` uses MiniMax only when `Provider == "minimax"`.
  Any other value, including empty, builds an `aiManagerProvider`.
- `aimanager.go:aiManagerProvider.Chat` sends `POST {URL}/v1/chat` with JSON
  `aiManagerChatRequest` and HTTP Basic auth (`LoginID`/`SecretKey`). The API is
  ai-manager's own format, not OpenAI-compatible, and the reply text is read
  from `text`.
- `aimanager.go:NewAIManagerProvider` trims trailing `/` from `URL`, defaults
  `Timeout` to 180s and `Caller` to `qa-automation`. The URL default
  `http://10.8.0.4:8099` (WireGuard address) comes from `AI_MANAGER_URL` in config.
- `aimanager.go:aiManagerProvider.Configured` requires non-empty `URL`,
  `LoginID`, and `SecretKey`. Otherwise `Chat` errors without any network call
  and `Health` returns `not_configured`.
- `aimanager.go:aiManagerProvider.Chat` treats non-200 status (message from the
  JSON `error` field or the first 200 bytes of the body) and blank `text` as
  errors. Response bodies are capped at 4 MiB (`io.LimitReader(..., 4<<20)`).
- `aimanager.go:aiManagerProvider.Health` probes unauthenticated
  `GET {URL}/v1/health` with a 3s timeout and caches the result for
  `healthCacheTTL` (30s) under `healthMu`. It returns `ok`, `status_<code>`, or
  `unreachable`.
- `minimax.go:minimaxProvider.Chat` sends `POST {baseURL}{chatEndpoint}` with
  `Authorization: Bearer <apiKey>`, returns `choices[0]`, and reports
  `CostUSD` as 0. `Health` never calls the network and returns `configured` or
  `not_configured`.
- `minimax.go:newMiniMaxProvider` defaults: base URL `https://api.minimax.io/v1`,
  model `MiniMax-M2.5`, endpoint `/chat/completions`. `NewServiceWithConfig`
  fixes the HTTP client timeout at 30s. `NewFromConfig` can raise only
  `Service.timeout` (the context deadline), not that client timeout.
- `aiService.go:Service.ChatMessages` applies `context.WithTimeout(s.timeout)`.
  `NewServiceWithProvider` defaults `s.timeout` to 180s. Only successful calls
  update `lastUsage` (guarded by `usageMu`).
- `aiService.go:Service.Chat` always uses a single `user` message with `Temperature: 0.7`.
- `aiService.go:Service.GenerateEmbedding` does not call any embedding API. It
  returns a deterministic 1536-dimension character-sum placeholder and errors
  only when the provider is not configured.
- `aiService.go:Service.ClassifyIssue` returns `frontend`, `backend`, or
  `unknown`. When the LLM answer is neither of the first two, it falls back to
  keyword matching.
- `aiService.go:Service.EstimateCost` uses fixed rates ($0.001 per 1K input,
  $0.01 per 1K output tokens). Prefer `LastUsage().CostUSD` when ai-manager
  reports a real cost.

- **AI switch.** `Service.SetGate(func() bool)` is asked on every use. While it returns false, `ChatMessages` returns `ErrDisabled` without calling the provider (no ledger row, no conversation) and `Configured()` is false; `Ready()` reports credentials only. No gate = on (tests, `cmd/verifyai`). The server wires it to `app_settings.ai_enabled`, off by default (`aiService.go`; `gate_test.go`).

## Side Effects

- `chain_provider.go:ChainProvider` makes outbound HTTP calls to the active AI Profile's `ai-manager` gateway (`/v1/chat`, `/v1/providers`, `/admin/usage`, `/admin/usage/recent`) and reads `ai_profiles` from MySQL via `ProfileStore`.
- `aimanager.go:aiManagerProvider.Chat` / `Health` make outbound HTTP calls to the legacy configured `ai-manager` gateway (`/v1/chat`, `/v1/health`).
- `minimax.go:minimaxProvider.Chat` makes outbound HTTPS calls to the MiniMax API.
- `aiService.go:Service.ClassifyIssue`, `GenerateSuggestion`, and
  `GenerateSkill` each trigger one chat call through the active provider.
- `aiService.go:Service.GenerateEmbedding` prints a warning to stdout on every call.
- `aiService.go:Service.ChatMessages` mutates in-memory `lastUsage`. The
  package does not access any database.

## Verification

- Run: `cd ai-backend && go test -mod=mod ./internal/services/ai/...`
  (`chain_provider_test.go` covers tier-pair fallback, multi-step exhausted error reporting, `ChatOpts.Tier` override, `GatewayReader` `Usage`/`Recent`, and `ProfileStore` secret-exfiltration/default-delete guards; `aimanager_test.go` covers legacy `aiManagerProvider`, `Service` usage recording, and the `ClassifyIssue` heuristic fallback; `gate_test.go` covers the AI on/off switch)

## Cost ledger
Every `ChatMessages` call (success or failure) is reported to the installed `CallRecorder`
(`recorder.go`). `SQLRecorder` inserts one row per call into `ai_call_log` with feature
(`ChatOpts.Feature`; `model` is ai-manager's `observed_model` when it sends one, else its `model`, which only echoes the requested/default model), caller, provider/model, tokens, `cost_usd`/`cost_idr`, `cost_source`,
latency and error. Usage returned by ai-manager is kept even when the call is rejected
(pinned-provider mismatch, empty text). Recording failures are logged and never affect the call.
