package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
)

// ChainProvider is the single-gate ("1 pintu") ChatProvider backed by ProfileStore.
// Every AI call resolves the active default profile live (no restart required when switching
// defaults) and executes its ordered tier-pair fallback chain with no_fallback=true.
type ChainProvider struct {
	store   *ProfileStore
	caller  string
	timeout time.Duration
	client  *http.Client
}

// NewChainProvider builds a single-gate ChainProvider backed by store.
func NewChainProvider(store *ProfileStore, caller string, timeout time.Duration) *ChainProvider {
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	if strings.TrimSpace(caller) == "" {
		caller = "qa-automation"
	}
	allowPrivate := store != nil && store.AllowPrivateURLs()
	return &ChainProvider{
		store:   store,
		caller:  caller,
		timeout: timeout,
		client:  newSafeHTTPClient(timeout, allowPrivate),
	}
}

func (c *ChainProvider) Name() string { return ProviderAIManager }

func (c *ChainProvider) Configured() bool {
	if c == nil || c.store == nil {
		return false
	}
	p, creds, err := c.store.GetWithCredentials(context.Background(), "")
	if err != nil || p.BaseURL == "" || len(p.Chain) == 0 {
		return false
	}
	if p.AuthType == ProfileAuthNone {
		return true
	}
	return !creds.Empty()
}

func (c *ChainProvider) Upstream() string {
	if c == nil || c.store == nil {
		return ""
	}
	p, _, err := c.store.GetWithCredentials(context.Background(), "")
	if err != nil || len(p.Chain) == 0 {
		return ""
	}
	return p.Name + " (" + p.Chain[0].Provider + ")"
}

// ActiveProfile returns the live default profile metadata (never credentials).
func (c *ChainProvider) ActiveProfile(ctx context.Context) (Profile, error) {
	if c == nil || c.store == nil {
		return Profile{}, ErrProfileNotFound
	}
	p, _, err := c.store.GetWithCredentials(ctx, "")
	return p, err
}

func (c *ChainProvider) Health(ctx context.Context) string {
	if c == nil || c.store == nil {
		return "not_configured"
	}
	p, creds, err := c.store.GetWithCredentials(ctx, "")
	if err != nil || p.BaseURL == "" {
		return "not_configured"
	}
	res := ProbeProfile(ctx, p, creds, c.store.AllowPrivateURLs())
	if res.OK {
		return "ok"
	}
	return "error"
}

// Chat executes the active default profile's fallback chain step by step.
func (c *ChainProvider) Chat(ctx context.Context, messages []models.Message, opts ChatOpts) (ChatResult, error) {
	if c == nil || c.store == nil {
		return ChatResult{}, errors.New("ai profiles store is not configured")
	}
	p, creds, err := c.store.GetWithCredentials(ctx, "")
	if err != nil {
		return ChatResult{}, fmt.Errorf("load active AI profile: %w", err)
	}
	if len(p.Chain) == 0 {
		return ChatResult{}, fmt.Errorf("active AI profile %q has no fallback steps", p.Name)
	}
	caller := c.caller
	if opts.Caller != "" {
		caller = opts.Caller
	}

	tier := strings.TrimSpace(opts.Tier)
	if tier == "" {
		tier = p.DefaultTier
	}

	var failures []string
	var lastErr error
	var lastRes ChatResult
	requestedProvider := p.Chain[0].Provider
	for i, step := range p.Chain {
		model := step.ModelForTier(tier)
		if i == 0 && opts.Model != "" {
			model = opts.Model
		}
		res, failKind, callErr := c.callStep(ctx, p, creds, step, model, caller, messages, opts)
		if callErr == nil {
			if i > 0 {
				res.Fallback = true
				res.RequestedProvider = requestedProvider
			}
			return res, nil
		}
		lastErr = callErr
		lastRes = ChatResult{
			Provider:          step.Provider,
			Model:             model,
			Fallback:          i > 0,
			RequestedProvider: requestedProvider,
		}
		label := stepLabel(step.Provider, model)
		if failKind != "" {
			failures = append(failures, fmt.Sprintf("[%d] %s (%s): %v", i+1, label, failKind, callErr))
		} else {
			failures = append(failures, fmt.Sprintf("[%d] %s: %v", i+1, label, callErr))
		}
		if i < len(p.Chain)-1 && failKind != "" && step.ShouldFallback(failKind) {
			log.Printf("ai-profile %q step %d (%s) failed (%s): %v — advancing to step %d (%s)",
				p.ID, i+1, label, failKind, callErr, i+2, p.Chain[i+1].Provider)
			continue
		}
		if len(failures) == 1 {
			return lastRes, fmt.Errorf("AI profile %q step 1 (%s): %w", p.Name, label, callErr)
		}
		return lastRes, fmt.Errorf("AI profile %q exhausted %d steps: %s", p.Name, len(failures), strings.Join(failures, "; "))
	}
	if len(failures) > 1 {
		return lastRes, fmt.Errorf("AI profile %q exhausted %d steps: %s", p.Name, len(failures), strings.Join(failures, "; "))
	}
	return lastRes, lastErr
}

func stepLabel(provider, model string) string {
	if model == "" {
		return provider
	}
	return provider + "/" + model
}

// adminGet calls a read-only ai-manager admin endpoint on the active default profile's gateway.
func (c *ChainProvider) adminGet(ctx context.Context, path string, q url.Values) ([]byte, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("ai-manager not configured")
	}
	p, creds, err := c.store.GetWithCredentials(ctx, "")
	if err != nil || p.BaseURL == "" {
		return nil, fmt.Errorf("ai-manager not configured")
	}
	if err := ValidateGatewayURL(p.BaseURL, c.store.AllowPrivateURLs()); err != nil {
		return nil, fmt.Errorf("ai-manager: %w", err)
	}
	u := strings.TrimRight(p.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	applyProfileAuth(req, p.AuthType, creds)
	cl := newSafeHTTPClient(15*time.Second, c.store.AllowPrivateURLs())
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ai-manager: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("ai-manager: read body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
			if len(e.Error) > 200 {
				e.Error = e.Error[:200]
			}
		}
		return nil, fmt.Errorf("ai-manager: status %d: %s", resp.StatusCode, e.Error)
	}
	return raw, nil
}

// Usage implements GatewayReader against the active default profile's ai-manager gateway.
func (c *ChainProvider) Usage(ctx context.Context, month string) (*GatewayUsage, error) {
	q := url.Values{}
	if month != "" {
		q.Set("month", month)
	}
	raw, err := c.adminGet(ctx, "/admin/usage", q)
	if err != nil {
		return nil, err
	}
	var out GatewayUsage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("ai-manager: bad usage payload: %w", err)
	}
	if out.Vendors == nil {
		out.Vendors = []GatewayVendor{}
	}
	return &out, nil
}

// Recent implements GatewayReader against the active default profile's ai-manager gateway.
func (c *ChainProvider) Recent(ctx context.Context, limit int) ([]GatewayCall, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	raw, err := c.adminGet(ctx, "/admin/usage/recent", q)
	if err != nil {
		return nil, err
	}
	return ParseGatewayCalls(raw)
}

func (c *ChainProvider) callStep(
	ctx context.Context,
	p Profile,
	creds ProfileCredentials,
	step FallbackStep,
	model, caller string,
	messages []models.Message,
	opts ChatOpts,
) (ChatResult, string, error) {
	body, err := json.Marshal(aiManagerChatRequest{
		Messages:    messages,
		Provider:    step.Provider,
		Model:       model,
		Temperature: opts.Temperature,
		MaxTokens:   opts.MaxTokens,
		Caller:      caller,
		NoFallback:  true,
	})
	if err != nil {
		return ChatResult{}, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.BaseURL, "/")+"/v1/chat", bytes.NewReader(body))
	if err != nil {
		return ChatResult{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	applyProfileAuth(req, p.AuthType, creds)

	resp, err := c.client.Do(req)
	if err != nil {
		return ChatResult{}, FallbackUnavailable, fmt.Errorf("gateway %s unreachable: %w", step.Provider, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	if resp.StatusCode != http.StatusOK {
		var errBody struct {
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
		}
		_ = json.Unmarshal(raw, &errBody)
		msg := strings.TrimSpace(errBody.Error)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		kind := classifyGatewayFailure(resp.StatusCode, errBody.ErrorCode, msg)
		return ChatResult{}, kind, fmt.Errorf("provider %s failed (%d): %s", step.Provider, resp.StatusCode, msg)
	}

	var parsed aiManagerChatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ChatResult{}, FallbackUnavailable, fmt.Errorf("decode gateway reply: %w", err)
	}
	usedModel := parsed.ObservedModel
	if usedModel == "" {
		usedModel = parsed.Model
	}
	if usedModel == "" {
		usedModel = model
	}
	usedProvider := parsed.Provider
	if usedProvider == "" {
		usedProvider = step.Provider
	}
	return ChatResult{
		Text:              parsed.Text,
		Provider:          usedProvider,
		Model:             usedModel,
		InputTokens:       parsed.InputTokens,
		OutputTokens:      parsed.OutputTokens,
		CostUSD:           parsed.CostUSD,
		CostIDR:           parsed.CostIDR,
		CostSource:        parsed.CostSource,
		Fallback:          parsed.Fallback,
		RequestedProvider: parsed.RequestedProvider,
	}, "", nil
}

func applyProfileAuth(req *http.Request, authType string, creds ProfileCredentials) {
	switch authType {
	case ProfileAuthBasic:
		if creds.LoginID != "" || creds.SecretKey != "" {
			req.SetBasicAuth(creds.LoginID, creds.SecretKey)
		}
	case ProfileAuthBearer:
		if creds.BearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+creds.BearerToken)
		}
	}
}

func classifyGatewayFailure(status int, errorCode, msg string) string {
	lower := strings.ToLower(msg)
	// Strip ai-manager's generic multi-account wrapper ("every <provider> account failed or
	// rate-limited: <cause>") so non-quota 502 errors (e.g. E2BIG / connection refused) are
	// classified as unavailable rather than quota.
	stripped := strings.ReplaceAll(lower, "failed or rate-limited", "")
	if status == http.StatusTooManyRequests ||
		strings.EqualFold(errorCode, "quota_exhausted") ||
		strings.Contains(stripped, "quota") ||
		strings.Contains(stripped, "weekly limit") ||
		strings.Contains(stripped, "rate limit") ||
		strings.Contains(stripped, "rate-limit") {
		return FallbackQuota
	}
	if status >= 500 {
		return FallbackUnavailable
	}
	return ""
}

// StepProbeResult reports reachability of one step in a profile's chain.
type StepProbeResult struct {
	Step      int    `json:"step"`
	Provider  string `json:"provider"`
	Available bool   `json:"available"`
	Note      string `json:"note,omitempty"`
}

// ProfileProbeResult is returned by POST /api/settings/ai-profiles/{id}/test.
type ProfileProbeResult struct {
	OK        bool              `json:"ok"`
	Message   string            `json:"message"`
	LatencyMS int64             `json:"latency_ms"`
	Steps     []StepProbeResult `json:"steps,omitempty"`
}

// ProbeProfile tests connectivity to a profile's gateway via read-only GET /v1/providers (capped at 256 KiB).
func ProbeProfile(ctx context.Context, p Profile, creds ProfileCredentials, allowPrivate bool) ProfileProbeResult {
	start := time.Now()
	if err := ValidateGatewayURL(p.BaseURL, allowPrivate); err != nil {
		return ProfileProbeResult{OK: false, Message: err.Error()}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/v1/providers", nil)
	if err != nil {
		return ProfileProbeResult{OK: false, Message: "invalid gateway URL"}
	}
	applyProfileAuth(req, p.AuthType, creds)
	cl := newSafeHTTPClient(10*time.Second, allowPrivate)
	resp, err := cl.Do(req)
	if err != nil {
		return ProfileProbeResult{OK: false, Message: "gateway unreachable: " + err.Error(), LatencyMS: time.Since(start).Milliseconds()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ProfileProbeResult{OK: false, Message: fmt.Sprintf("authentication failed (HTTP %d)", resp.StatusCode), LatencyMS: time.Since(start).Milliseconds()}
	}
	if resp.StatusCode != http.StatusOK {
		return ProfileProbeResult{OK: false, Message: fmt.Sprintf("gateway answered HTTP %d", resp.StatusCode), LatencyMS: time.Since(start).Milliseconds()}
	}
	var payload struct {
		Providers []struct {
			Name      string `json:"name"`
			Available bool   `json:"available"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ProfileProbeResult{OK: false, Message: "unexpected /v1/providers response", LatencyMS: time.Since(start).Milliseconds()}
	}
	avail := map[string]bool{}
	for _, pr := range payload.Providers {
		avail[strings.ToLower(pr.Name)] = pr.Available
	}
	steps := make([]StepProbeResult, 0, len(p.Chain))
	anyAvail := false
	for i, st := range p.Chain {
		ok, found := avail[strings.ToLower(st.Provider)]
		note := "available"
		if !found {
			note = "not listed on gateway"
		} else if !ok {
			note = "disabled or unhealthy"
		} else {
			anyAvail = true
		}
		steps = append(steps, StepProbeResult{Step: i + 1, Provider: st.Provider, Available: ok, Note: note})
	}
	msg := fmt.Sprintf("Connected in %dms (%d providers reported)", time.Since(start).Milliseconds(), len(payload.Providers))
	if !anyAvail && len(steps) > 0 {
		msg = "Gateway reachable, but none of this profile's providers are currently available"
	}
	return ProfileProbeResult{
		OK:        anyAvail || len(steps) == 0,
		Message:   msg,
		LatencyMS: time.Since(start).Milliseconds(),
		Steps:     steps,
	}
}
