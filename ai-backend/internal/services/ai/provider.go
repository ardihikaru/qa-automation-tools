package ai

import (
	"context"

	"github.com/qa-automation/ai-backend/internal/models"
)

// Provider names accepted by AI_PROVIDER.
const (
	ProviderAIManager = "ai-manager"
	ProviderMiniMax   = "minimax"
)

// ChatOpts are per-call tuning knobs. Zero values mean "provider default".
type ChatOpts struct {
	Temperature float64
	MaxTokens   int
	// Model overrides the configured upstream model for step 0 of this call. Empty = resolve from
	// the active profile's tier pair (or the provider's default model).
	Model string
	// Tier selects the active AI profile's tier-pair slot ("heavy" or "standard") across every step
	// of the fallback chain. Empty = the active profile's DefaultTier. Ignored on step 0 if Model is set.
	Tier string
	// Feature labels the call for the cost ledger (e.g. "classify-issue"); Caller is sent to
	// ai-manager for its own usage attribution. Both are optional.
	Feature string
	Caller  string
	// Conversation names the work this call belongs to (AI_CONVERSATIONS.md); nil = a
	// conversation of its own (kind "call").
	Conversation *ConvRef
	// ReplyKind, when set, labels the stored reply (AI_CONVERSATIONS.md message kinds; the v2
	// case automation's read_request, handoff, review). nil or "" = "reply".
	ReplyKind func(reply string) string

	// onRequest receives the request-reply status changes of this call (set by Service, read by
	// the ai-manager providers; nil = nobody listens). Unexported: callers cannot set it.
	onRequest func(provider string, st RequestStatus)
}

// reportFor returns the status callback for one ai-manager request sent to provider, or nil.
func (o ChatOpts) reportFor(provider string) func(RequestStatus) {
	if o.onRequest == nil {
		return nil
	}
	return func(st RequestStatus) { o.onRequest(provider, st) }
}

// ChatResult is the provider-neutral reply of a chat call.
type ChatResult struct {
	Text              string
	Provider          string // upstream provider that actually answered (e.g. antigravity, minimax)
	Model             string
	InputTokens       int
	OutputTokens      int
	CostUSD           float64
	CostIDR           float64
	CostSource        string // "" = real cost, "payg_estimate" = notional subscription cost
	Fallback          bool
	RequestedProvider string
}

// Off reports whether v has an on/off switch (*Service does) and it is off.
func Off(v any) bool {
	s, ok := v.(interface{ Enabled() bool })
	return ok && !s.Enabled()
}

// ChatProvider is the single seam between the backend and any LLM gateway.
// Implementations: aiManagerProvider (default, via WireGuard) and minimaxProvider (fallback).
type ChatProvider interface {
	// Name returns the AI_PROVIDER value this implementation answers to.
	Name() string
	// Configured reports whether the credentials needed to call the provider are present.
	Configured() bool
	// Chat sends the messages and returns the first completion.
	Chat(ctx context.Context, messages []models.Message, opts ChatOpts) (ChatResult, error)
	// Health returns "ok" when the upstream is reachable, otherwise a short reason.
	Health(ctx context.Context) string
	// Upstream names the model backend actually targeted (e.g. "claude-ardi"); "" if not pinned.
	Upstream() string
}
