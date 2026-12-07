package caseauto

import (
	"context"
	"testing"

	"github.com/qa-automation/ai-backend/internal/models"
	"github.com/qa-automation/ai-backend/internal/services/ai"
)

type llmNoUpstream struct{}

func (llmNoUpstream) ChatMessages(context.Context, []models.Message, ai.ChatOpts) (string, error) {
	return "", nil
}

type llmWithUpstream struct {
	llmNoUpstream
	name string
}

func (l llmWithUpstream) Upstream() string { return l.name }

func TestUpstreamName(t *testing.T) {
	cases := []struct {
		name string
		l    LLM
		want string
	}{
		{"names the configured upstream", llmWithUpstream{name: "claude-ardi"}, "claude-ardi"},
		{"empty upstream falls back", llmWithUpstream{}, "the AI"},
		{"fake without Upstream falls back", llmNoUpstream{}, "the AI"},
		{"nil falls back", nil, "the AI"},
	}
	for _, c := range cases {
		if got := UpstreamName(c.l); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
