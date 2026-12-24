package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/testdb"
)

// composeChat answers the composer with a fixed reply and records what it was sent.
type composeChat struct {
	reply string
	next  []string // replies before `reply`
	err   error    // returned once next is used up
	sent  []models.Message
}

func (c *composeChat) Configured() bool         { return true }
func (c *composeChat) LastUsage() ai.ChatResult { return ai.ChatResult{} }
func (c *composeChat) ChatMessages(_ context.Context, m []models.Message, _ ai.ChatOpts) (string, error) {
	c.sent = m
	if len(c.next) > 0 {
		r := c.next[0]
		c.next = c.next[1:]
		return r, nil
	}
	return c.reply, c.err
}

// TestStoryAuthoringDB: compose (context from the DB), submit (story + case drafts + links), details
// update, entity read, publish rekey and draft delete, against a scratch MySQL.
func TestStoryAuthoringDB(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	pid := setupProduct(t, d, TestCatalogFormatName)
	repo := &fakeRepo{}
	repo.set("1111111111111111111111111111111111111111", map[string]string{"docs/modules/A-core.md": modA, "docs/test-catalog/svc/out.md": epic})
	s := &Syncer{DB: d, AI: &fakeAI{}, ReadTree: repo.read, syncTimeout: time.Minute, aiTimeout: time.Minute}
	id, err := s.Start(ctx, pid, TriggerManual, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := waitSync(t, d, id); r.status != "succeeded" {
		t.Fatalf("sync: %+v", r)
	}

	if _, err := s.ComposeStory(ctx, pid, ComposeRequest{EpicCode: "OUT", Text: "x"}); err != ErrComposeDisabled {
		t.Fatalf("no composer: %v", err)
	}
	chat := &composeChat{reply: `{"story_text":"As a clerk I want to search so that I find patients","description":"Search, then open.","flow_mermaid":"flowchart TD\nA[\"search\"]-->B{\"found?\"}",
"linked_cases":[{"code":"TC-OUT-001","reason":"search works"},{"code":"TC-NOPE-001","reason":"x"}],"new_cases":[{"scenario":"Given no match, when searching, then empty","polarity":"-","level":"API","priority":"P1"}]}`}
	s.SetComposer(chat)
	res, err := s.ComposeStory(ctx, pid, ComposeRequest{Lang: "en", EpicCode: "OUT", Text: "clerk searches patients", FeatureCodes: []string{"A01.01"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates != 2 || len(res.LinkedCases) != 1 || len(res.NewCases) != 1 {
		t.Fatalf("compose: %+v", res)
	}
	if !strings.Contains(chat.sent[1].Content, "TC-OUT-002") {
		t.Fatal("the epic's cases were not sent")
	}

	// Failures: a timeout, an unusable reply twice, and a reply that only lacks a valid flow.
	req := ComposeRequest{EpicCode: "OUT", Text: "x"}
	var ce *ComposeError
	bad := &composeChat{err: context.DeadlineExceeded}
	s.SetComposer(bad)
	if _, err := s.ComposeStory(ctx, pid, req); !errors.As(err, &ce) || !ce.Timeout {
		t.Fatalf("timeout: %v", err)
	}
	s.SetComposer(&composeChat{reply: `{"story_text": "cut`})
	if _, err := s.ComposeStory(ctx, pid, req); !errors.As(err, &ce) || !ce.BadReply {
		t.Fatalf("bad reply: %v", err)
	}
	noFlow := strings.Replace(chat.reply, "flowchart TD", "sequenceDiagram", 1)
	bad = &composeChat{next: []string{noFlow}, err: context.DeadlineExceeded}
	s.SetComposer(bad)
	if r, err := s.ComposeStory(ctx, pid, req); err != nil || r.FlowMermaid != "" || len(r.Notes) != 1 || len(r.NewCases) != 1 {
		t.Fatalf("a proposal without a valid flow must be kept: %+v %v", r, err)
	}

	res.FlowMermaid += "\nB-->C[\"NEW-1\"]"
	story, err := s.SubmitComposedStory(ctx, pid, "", ComposeSubmit{EpicCode: "OUT", Text: res.StoryText, FeatureCodes: []string{"A01.01"},
		Description: res.Description, FlowMermaid: res.FlowMermaid, Links: []ComposeLink{{Code: "TC-OUT-001", Reason: "reuse"}}, NewCases: res.NewCases})
	if err != nil {
		t.Fatal(err)
	}
	code := story["code"].(string)
	if !strings.HasPrefix(code, "L-S") || story["description"] != "Search, then open." || !strings.HasPrefix(story["flow_mermaid"].(string), "flowchart TD") {
		t.Fatalf("story: %+v", story)
	}
	if lc := story["linked_cases"].([]Item); len(lc) != 1 || lc[0]["code"] != "TC-OUT-001" || lc[0]["link_reason"] != "reuse" {
		t.Fatalf("linked: %+v", story["linked_cases"])
	}
	if tcs := story["test_cases"].([]Item); len(tcs) != 1 || tcs[0]["status"] != "planned" {
		t.Fatalf("new cases: %+v", story["test_cases"])
	}
	draftCase := story["test_cases"].([]Item)[0]["code"].(string)
	if f := story["flow_mermaid"].(string); !strings.Contains(f, `C["`+draftCase+`"]`) || strings.Contains(f, "NEW-1") {
		t.Fatalf("the flow must name the draft case: %s", f)
	}
	tc, err := s.Entity(ctx, pid, TypeTestCase, "TC-OUT-001")
	if err != nil {
		t.Fatal(err)
	}
	if lf := tc["linked_from_stories"].([]Item); len(lf) != 1 || lf[0]["code"] != code {
		t.Fatalf("linked_from_stories: %+v", tc["linked_from_stories"])
	}

	// Details on a synced story; a bad flow is refused.
	if _, err := s.UpdateStoryDetails(ctx, pid, "US-OUT-02", "", StoryDetailsBody{FlowMermaid: "sequenceDiagram"}); err == nil {
		t.Fatal("bad flow accepted")
	}
	st, err := s.UpdateStoryDetails(ctx, pid, "US-OUT-02", "", StoryDetailsBody{Lang: "en", Description: "edit flow", Links: []ComposeLink{{Code: "TC-OUT-001"}}})
	if err != nil {
		t.Fatal(err)
	}
	if st["description"] != "edit flow" || len(st["linked_cases"].([]Item)) != 1 {
		t.Fatalf("details: %+v", st)
	}

	// Publish re-key: the details and links follow the story to its repo code.
	err = d.WithTx(ctx, func(tx *sql.Tx) error { return s.rekey(ctx, tx, pid, TypeStory, code, "US-OUT-01") })
	if err != nil {
		t.Fatal(err)
	}
	pub, err := s.Entity(ctx, pid, TypeStory, "US-OUT-01")
	if err != nil {
		t.Fatal(err)
	}
	if pub["description"] != "Search, then open." || len(pub["linked_cases"].([]Item)) != 1 {
		t.Fatalf("rekeyed: %+v", pub)
	}

	// Publishing the case puts its repo code in the flow.
	if err := d.WithTx(ctx, func(tx *sql.Tx) error { return s.rekey(ctx, tx, pid, TypeTestCase, draftCase, "TC-OUT-002") }); err != nil {
		t.Fatal(err)
	}
	if pub, err = s.Entity(ctx, pid, TypeStory, "US-OUT-01"); err != nil || !strings.Contains(pub["flow_mermaid"].(string), `C["TC-OUT-002"]`) {
		t.Fatalf("flow after publish: %v %v", pub["flow_mermaid"], err)
	}

	// Deleting a case draft removes its links; the translator plan sees the description.
	var n int
	_ = d.QueryRow(ctx, `SELECT COUNT(*) FROM kb_story_case_links WHERE product_id = ? AND story_code = ?`, pid, code).Scan(&n)
	if n != 0 {
		t.Fatalf("%d links left on the draft code", n)
	}
	tr := NewTranslator(ctx, s, chat, TranslatorConfig{Model: "m"})
	pl, err := tr.plan(ctx, pid, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range pl.pending {
		if f.et == TypeStory && f.name == "description" && f.code == "US-OUT-02" {
			found = true
		}
	}
	if !found {
		t.Fatal("the description is not planned for translation")
	}
}
