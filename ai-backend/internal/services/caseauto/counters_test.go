package caseauto

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/models"
)

func TestCounterLimits(t *testing.T) {
	want := map[string]struct {
		limit int
		msg   string
	}{
		CounterLLMCalls:         {40, "llm call budget spent"},
		CounterSliceFixes:       {3, "slice could not produce a valid page object"},
		CounterReviewChanges:    {2, "review did not converge"},
		CounterReviewerRefusals: {1, "reviewer reply invalid"},
		CounterSpecRepairs:      {3, "the spec still fails after 3 repairs: TC-APP-001 failed"},
		CounterPORequests:       {2, "page object requested too often"},
		CounterChangeRounds:     {2, "changes were requested too many times by a reviewer"},
	}
	for name, w := range want {
		var c Counters
		detail := map[string]string{CounterSpecRepairs: "TC-APP-001 failed", CounterChangeRounds: " by a reviewer"}[name]
		for i := 1; i <= w.limit; i++ {
			if err := c.Inc(name, detail); err != nil {
				t.Fatalf("%s: %d within limit failed: %v", name, i, err)
			}
		}
		err := c.Inc(name, detail)
		var le *LimitError
		if !errors.As(err, &le) || le.Counter != name || err.Error() != w.msg {
			t.Errorf("%s: past the limit: %v", name, err)
		}
		if c.Get(name) != w.limit+1 {
			t.Errorf("%s: value %d", name, c.Get(name))
		}
	}
	var c Counters
	c.SliceFixes, c.ReviewerRefusals, c.SpecRepairs = 3, 1, 3
	for _, n := range []string{CounterSliceFixes, CounterReviewerRefusals, CounterSpecRepairs} {
		if err := c.Reset(n); err != nil || c.Get(n) != 0 {
			t.Errorf("reset %s: %v", n, err)
		}
	}
	for _, n := range []string{CounterLLMCalls, CounterReviewChanges, CounterPORequests, CounterChangeRounds} {
		if err := c.Reset(n); err == nil {
			t.Errorf("job-scoped %s reset", n)
		}
	}
}

func TestAssembleRolePrompt(t *testing.T) {
	files := []PromptPart{{Name: "standards:agent.md", Text: "AGENT"}, {Name: "standards:skill.md", Text: strings.Repeat("s", 30<<10)}}
	always := []PromptPart{
		{Name: "automation:AGENTS.md#2", Text: strings.Repeat("a", 10<<10)},
		{Name: "automation:pipeline.md#4", Text: strings.Repeat("b", 10<<10)},
		{Name: "automation:pipeline.md#7", Text: strings.Repeat("c", 20<<10)},
	}
	got, err := AssembleRolePrompt(files, always, "CASE: TC-APP-001")
	if err != nil {
		t.Fatal(err)
	}
	// Fixed order: prompt files, always sections, rest.
	ia, is, iA, iB, iCase := strings.Index(got.Text, "AGENT"), strings.Index(got.Text, "sss"), strings.Index(got.Text, "aaa"), strings.Index(got.Text, "bbb"), strings.Index(got.Text, "CASE:")
	if !(ia < is && is < iA && iA < iB && iB < iCase) {
		t.Fatalf("order: %d %d %d %d %d", ia, is, iA, iB, iCase)
	}
	// The skill file is clipped at 24 KiB.
	if !strings.Contains(got.Text, fmt.Sprintf("[clipped at 24 KiB of %d]", 30<<10)) || strings.Count(got.Text, "s") > 25<<10 {
		t.Fatal("prompt file not clipped")
	}
	// 24 + 20 (a+b) + 20 (c) > 64 KiB: the last always section is cut and named.
	if len(got.Cut) != 1 || got.Cut[0] != "automation:pipeline.md#7" || strings.Contains(got.Text, "ccc") {
		t.Fatalf("cut: %v", got.Cut)
	}
	if !strings.HasSuffix(got.Text, "CASE: TC-APP-001") {
		t.Fatal("rest missing")
	}
	// Cut last first: when two must go, the last two go.
	big := []PromptPart{{Name: "x1", Text: strings.Repeat("a", 30<<10)}, {Name: "x2", Text: strings.Repeat("b", 10<<10)}, {Name: "x3", Text: strings.Repeat("c", 10<<10)}}
	got, err = AssembleRolePrompt(files, big, "")
	if err != nil || len(got.Cut) != 2 || got.Cut[0] != "x3" || got.Cut[1] != "x2" {
		t.Fatalf("cut order: %v %v", got.Cut, err)
	}
	// Part 1 over 64 KiB fails.
	var many []PromptPart
	for i := 0; i < 3; i++ {
		many = append(many, PromptPart{Name: fmt.Sprintf("p%d", i), Text: strings.Repeat("p", 23<<10)})
	}
	if _, err := AssembleRolePrompt(many, nil, ""); !errors.Is(err, ErrRolePromptTooLarge) || err.Error() != "role prompt too large" {
		t.Fatalf("role prompt too large: %v", err)
	}
}

func TestFitMessages(t *testing.T) {
	readAns := func(path string, n int) string {
		return ReadPreface + "\n\n=== NEED automation:" + path + " (1, full) ===\n" + strings.Repeat("r", n)
	}
	msgs := []models.Message{
		{Role: "user", Kind: "prompt", Content: strings.Repeat("p", 50)},
		{Role: "assistant", Kind: "read_request", Content: "NEED: automation:a.ts"},
		{Role: "user", Kind: MessageKindReadResult, Content: readAns("a.ts", 100)},
		{Role: "assistant", Kind: "read_request", Content: "NEED: automation:b.ts"},
		{Role: "user", Kind: MessageKindReadResult, Content: readAns("b.ts", 100)},
	}
	total := MessagesSize(msgs)
	out, dropped, err := FitMessages(msgs, total)
	if err != nil || len(dropped) != 0 || MessagesSize(out) != total {
		t.Fatalf("no trim needed: %v %v", dropped, err)
	}
	// Just over the cap: only the oldest read result is dropped.
	out, dropped, err = FitMessages(msgs, total-10)
	if err != nil || len(dropped) != 1 || out[2].Content != "[read result dropped: automation:a.ts]" || out[4].Content != msgs[4].Content {
		t.Fatalf("oldest first: %v %v %q", dropped, err, out[2].Content)
	}
	if msgs[2].Content == out[2].Content {
		t.Fatal("input modified")
	}
	// Both dropped when needed; still too large fails.
	if _, dropped, err = FitMessages(msgs, total-200); err != nil || len(dropped) != 2 {
		t.Fatalf("both: %v %v", dropped, err)
	}
	if _, _, err = FitMessages(msgs, 60); !errors.Is(err, ErrPromptTooLarge) || err.Error() != "prompt too large" {
		t.Fatalf("too large: %v", err)
	}
}
