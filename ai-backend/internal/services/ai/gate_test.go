package ai

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
)

type countingProvider struct{ calls int }

func (p *countingProvider) Name() string                  { return "fake" }
func (p *countingProvider) Configured() bool              { return true }
func (p *countingProvider) Health(context.Context) string { return "ok" }
func (p *countingProvider) Upstream() string              { return "" }
func (p *countingProvider) Chat(context.Context, []models.Message, ChatOpts) (ChatResult, error) {
	p.calls++
	return ChatResult{Text: "hi"}, nil
}

func TestGateOffNeverCallsTheProvider(t *testing.T) {
	p := &countingProvider{}
	s := NewServiceWithProvider(p, time.Second)
	if !s.Enabled() || !s.Configured() {
		t.Fatal("without a gate the service is on")
	}
	on := false
	s.SetGate(func() bool { return on })
	if _, err := s.Chat("x"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want ErrDisabled", err)
	}
	if p.calls != 0 || s.Configured() || !s.Ready() || !Off(s) {
		t.Fatalf("off: calls=%d configured=%v ready=%v off=%v", p.calls, s.Configured(), s.Ready(), Off(s))
	}
	on = true
	if _, err := s.Chat("x"); err != nil || p.calls != 1 || Off(s) {
		t.Fatalf("on again: err=%v calls=%d", err, p.calls)
	}
}
