package caseauto

// Counters, limits and prompt-size rules of the v2 machine (CASE_AUTOMATION_AGENT.md §7.1). All
// limits are built in; the manifest cannot change them.

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/qa-automation/ai-backend/internal/models"
)

// Counter names (also the JSON keys of payload.counters).
const (
	CounterLLMCalls         = "llm_calls"         // job
	CounterSliceFixes       = "slice_fixes"       // one slice turn
	CounterReviewChanges    = "review_changes"    // job, never reset
	CounterReviewerRefusals = "reviewer_refusals" // one review
	CounterSpecRepairs      = "spec_repairs"      // one spec round
	CounterPORequests       = "po_requests"       // job
	CounterChangeRounds     = "change_rounds"     // job
	// CounterSpecReviewChanges counts the spec reviews that asked for changes (specreview.go; only
	// with a coding policy).
	CounterSpecReviewChanges = "spec_review_changes" // job, never reset
)

// CounterLimits are the §7.1 limits: a counter may reach its limit; the increment past it fails.
var CounterLimits = map[string]int{
	CounterLLMCalls:         50,
	CounterSliceFixes:       3,
	CounterReviewChanges:    2,
	CounterReviewerRefusals: 1,
	CounterSpecRepairs:      3,
	CounterPORequests:       2,
	CounterChangeRounds:     2,

	CounterSpecReviewChanges: 3,
}

// counterFailures are the exact failure texts of §7.1. spec_repairs and change_rounds take a
// detail (the last failure, or v1's "byText" of the answer).
var counterFailures = map[string]string{
	CounterLLMCalls:         "llm call budget spent",
	CounterSliceFixes:       "slice could not produce a valid page object",
	CounterReviewChanges:    "review did not converge",
	CounterReviewerRefusals: "reviewer reply invalid",
	CounterSpecRepairs:      "the spec still fails after 3 repairs: ",
	CounterPORequests:       "page object requested too often",
	CounterChangeRounds:     "changes were requested too many times",

	CounterSpecReviewChanges: "the spec review did not converge: ",
}

// Counters is payload.counters of a v2 job.
type Counters struct {
	LLMCalls         int `json:"llm_calls"`
	SliceFixes       int `json:"slice_fixes"`
	ReviewChanges    int `json:"review_changes"`
	ReviewerRefusals int `json:"reviewer_refusals"`
	SpecRepairs      int `json:"spec_repairs"`
	PORequests       int `json:"po_requests"`
	ChangeRounds     int `json:"change_rounds"`

	SpecReviewChanges int `json:"spec_review_changes"`
}

// LimitError is a counter that went past its limit; Error() is the job's failure text.
type LimitError struct {
	Counter string
	Message string
}

func (e *LimitError) Error() string { return e.Message }

func (c *Counters) field(name string) *int {
	switch name {
	case CounterLLMCalls:
		return &c.LLMCalls
	case CounterSliceFixes:
		return &c.SliceFixes
	case CounterReviewChanges:
		return &c.ReviewChanges
	case CounterReviewerRefusals:
		return &c.ReviewerRefusals
	case CounterSpecRepairs:
		return &c.SpecRepairs
	case CounterPORequests:
		return &c.PORequests
	case CounterChangeRounds:
		return &c.ChangeRounds
	case CounterSpecReviewChanges:
		return &c.SpecReviewChanges
	}
	return nil
}

// Get returns a counter's value (0 for an unknown name).
func (c *Counters) Get(name string) int {
	if f := c.field(name); f != nil {
		return *f
	}
	return 0
}

// Inc counts one event. When the count goes past the limit it returns a *LimitError carrying the
// §7.1 failure text (detail is appended for spec_repairs, and for change_rounds as v1 does with
// the answer's "byText"); the counter keeps the new value. An unknown name panics (programming
// error).
func (c *Counters) Inc(name, detail string) error {
	f := c.field(name)
	if f == nil {
		panic("caseauto: unknown counter " + name)
	}
	*f++
	if *f <= CounterLimits[name] {
		return nil
	}
	msg := counterFailures[name]
	switch name {
	case CounterSpecRepairs:
		msg += detail
	case CounterChangeRounds, CounterSpecReviewChanges:
		msg += detail
	}
	return &LimitError{Counter: name, Message: msg}
}

// Reset sets a per-turn/per-round counter back to 0 (slice_fixes at a new slice turn,
// reviewer_refusals at a new review, spec_repairs at a new spec round). Job-scoped counters
// (llm_calls, review_changes, po_requests, change_rounds) are never reset; Reset refuses them.
func (c *Counters) Reset(name string) error {
	switch name {
	case CounterSliceFixes, CounterReviewerRefusals, CounterSpecRepairs:
		*c.field(name) = 0
		return nil
	}
	return fmt.Errorf("counter %s is job-scoped and never reset", name)
}

// Prompt size limits (§7.1 Prompt size).
const (
	// NoSizeLimit is a size no prompt or read can reach; it switches a byte cap off.
	NoSizeLimit        = 1 << 40
	MaxCallBytes       = NoSizeLimit // one call's messages: not capped
	MaxRolePartsBytes  = NoSizeLimit // parts 1-2 of a role's first prompt: not capped
	MaxPromptFileBytes = 24 << 10    // each role prompt file
)

// Message kinds of the v2 conversations that the size rules know about.
const MessageKindReadResult = "read_result"

// Prompt size failures (§7.1).
var (
	ErrRolePromptTooLarge = errors.New("role prompt too large")
	ErrPromptTooLarge     = errors.New("prompt too large")
)

// PromptPart is one named piece of a role prompt (a prompt file, or an always section).
type PromptPart struct {
	Name string // repo-qualified path, for headers and the "cut" list
	Text string
}

// AssembledPrompt is a role's first prompt.
type AssembledPrompt struct {
	Text string
	// Cut names the always parts that were left out to stay under MaxRolePartsBytes (for the warn event).
	Cut []string
}

// AssembleRolePrompt builds a role's first prompt in the fixed §7.1 order: (1) the role's prompt
// files, each clipped at 24 KiB; (2) the always sections in manifest order; (3) rest (the case,
// fixtures, client docs, examples, learned policies, existing page objects; clipped by the
// caller as v1 does). Parts 1-2 together stay ≤ MaxRolePartsBytes (not capped today): part 1 alone over it is
// ErrRolePromptTooLarge; otherwise always parts are dropped whole, the last one first, until
// parts 1-2 fit, and named in Cut. The size counts the headers this function adds.
func AssembleRolePrompt(promptFiles, always []PromptPart, rest string) (AssembledPrompt, error) {
	var p1 strings.Builder
	for _, f := range promptFiles {
		text := f.Text
		if len(text) > MaxPromptFileBytes {
			text = clipBytes(text, MaxPromptFileBytes) + fmt.Sprintf("\n[clipped at 24 KiB of %d]", len(f.Text))
		}
		fmt.Fprintf(&p1, "=== ROLE PROMPT %s ===\n%s\n\n", f.Name, strings.TrimRight(text, "\n"))
	}
	if p1.Len() > MaxRolePartsBytes {
		return AssembledPrompt{}, ErrRolePromptTooLarge
	}
	sections := make([]string, len(always))
	for i, a := range always {
		sections[i] = fmt.Sprintf("=== %s ===\n%s\n\n", a.Name, strings.TrimRight(a.Text, "\n"))
	}
	keep := len(sections)
	size := func(n int) int {
		t := p1.Len()
		for _, s := range sections[:n] {
			t += len(s)
		}
		return t
	}
	for keep > 0 && size(keep) > MaxRolePartsBytes {
		keep--
	}
	var out AssembledPrompt
	for i := len(always) - 1; i >= keep; i-- {
		out.Cut = append(out.Cut, always[i].Name)
	}
	var b strings.Builder
	b.WriteString(p1.String())
	for _, s := range sections[:keep] {
		b.WriteString(s)
	}
	b.WriteString(rest)
	out.Text = b.String()
	return out, nil
}

// MessagesSize is the size the call cap counts: the bytes of every message's content.
func MessagesSize(msgs []models.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
	}
	return n
}

var fileBlockRe = regexp.MustCompile("(?ms)^[ \t]*FILE:[ \t]*(\\S+)[ \t]*\r?\n(?:[ \t]*\r?\n)*[ \t]*```[A-Za-z]*[ \t]*\r?\n.*?\r?\n[ \t]*```[ \t]*$")

// FitMessages enforces the per-call cap (max bytes, MaxCallBytes in production) on a
// conversation that is already redacted. While it is too large it shortens, oldest first and in
// this order:
//
//  1. FILE blocks of the role's earlier replies whose file a later reply returned again;
//  2. read results ("[read result dropped: <path>, …]", the targets its answer named);
//  3. earlier refusals, feedback and run results;
//  4. the role's earlier replies, whole.
//
// The first prompt, the last message and the role's last reply with files are never touched. If it
// still does not fit, ErrPromptTooLarge. The input slice is not modified; the returned slice is
// what to send. dropped lists the placeholders written.
func FitMessages(msgs []models.Message, max int) ([]models.Message, []string, error) {
	out := make([]models.Message, len(msgs))
	copy(out, msgs)
	var dropped []string
	size := MessagesSize(out)
	set := func(i int, text, note string) {
		if len(text) >= len(out[i].Content) {
			return
		}
		size -= len(out[i].Content) - len(text)
		out[i].Content = text
		dropped = append(dropped, note)
	}
	newest := map[string]int{} // file -> the last reply that returned it
	lastFiles := -1
	for i, m := range out {
		if m.Role != "assistant" {
			continue
		}
		for _, b := range fileBlockRe.FindAllStringSubmatch(m.Content, -1) {
			newest[b[1]], lastFiles = i, i
		}
	}
	for i := 1; i < len(out) && size > max; i++ {
		if out[i].Role != "assistant" {
			continue
		}
		var paths []string
		text := fileBlockRe.ReplaceAllStringFunc(out[i].Content, func(b string) string {
			p := fileBlockRe.FindStringSubmatch(b)[1]
			if newest[p] == i {
				return b
			}
			paths = append(paths, p)
			return "[" + p + ": superseded by a later reply]"
		})
		if len(paths) > 0 {
			set(i, text, "[superseded files dropped: "+strings.Join(paths, ", ")+"]")
		}
	}
	for i := 1; i < len(out) && size > max; i++ {
		if out[i].Kind != MessageKindReadResult || strings.HasPrefix(out[i].Content, "[read result dropped:") {
			continue
		}
		paths := DropReadResultPaths(out[i].Content)
		if len(paths) == 0 {
			paths = []string{"unknown"}
		}
		ph := "[read result dropped: " + strings.Join(paths, ", ") + "]"
		set(i, ph, ph)
	}
	const older = "[older message dropped: its point was handled in a later turn]"
	for i := 1; i < len(out)-1 && size > max; i++ {
		if k := out[i].Kind; k == "refusal" || k == "feedback" || k == "run_result" {
			set(i, older, older)
		}
	}
	for i := 1; i < len(out)-1 && size > max; i++ {
		if out[i].Role != "assistant" || i == lastFiles {
			continue
		}
		ph := "[earlier reply dropped]"
		var paths []string
		for _, b := range fileBlockRe.FindAllStringSubmatch(out[i].Content, -1) {
			paths = append(paths, b[1])
		}
		if len(paths) > 0 {
			ph = "[earlier reply dropped: it returned " + strings.Join(paths, ", ") + "; NEED a file to see it as it is now]"
		}
		set(i, ph, ph)
	}
	if size > max {
		return nil, dropped, ErrPromptTooLarge
	}
	return out, dropped, nil
}
