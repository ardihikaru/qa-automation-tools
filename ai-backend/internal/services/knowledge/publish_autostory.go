package knowledge

// Auto stories for story-less draft test cases. The catalog puts every test case under a story,
// but GAOS case proposals (api/gaos_case_proposals.go) and the draft form both allow a case with no
// story. Before a publish, AttachAutoStories gives each group of story-less drafts of an epic one
// local story draft (no feature: the renderer writes it as unmapped) and points the cases at it, so
// they publish with it. A group is one GAOS bundle (the "Proposed by GAOS for <bundle>" detail), or
// every other story-less case of the epic.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// gaosDetailRe reads the bundle out of a GAOS-proposed case's reason_detail.
var gaosDetailRe = regexp.MustCompile(`^Proposed by GAOS for (\S+?)(?: \(task ([^)]{1,64})\))?: (.*)$`)

// AutoStory is the story draft a group of story-less cases gets.
type AutoStory struct {
	Code  string   `json:"code"`
	Text  string   `json:"text"`
	Cases []string `json:"cases"`
	// Exists is true when the story draft is already in the database (a retry reuses it).
	Exists bool `json:"exists"`
}

// AutoStoryCode is the code of a group's story draft: stable, so a retry reuses it.
func AutoStoryCode(pid int, epic, group string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{strconv.Itoa(pid), epic, group}, "|")))
	return "L-S" + strings.ToUpper(hex.EncodeToString(h[:])[:8])
}

// autoStoryGroup returns the group key and the story text for a story-less case.
func autoStoryGroup(epic, detail string) (key, text string) {
	if m := gaosDetailRe.FindStringSubmatch(strings.TrimSpace(detail)); m != nil {
		text = "Test cases proposed by GAOS for " + m[1]
		if m[2] != "" {
			text += " (task " + m[2] + ")"
		}
		if urls := strings.Fields(m[3]); len(urls) > 0 {
			text += ": " + strings.Join(urls, " ")
		}
		return "gaos:" + m[1], text
	}
	return "manual", "Test cases for epic " + epic + " added in the QA tool"
}

// PlanAutoStories lists the story drafts a publish of the epic would create or reuse, without writing.
func (s *Syncer) PlanAutoStories(ctx context.Context, pid int, epic string) ([]AutoStory, error) {
	rs, err := s.DB.Query(ctx, `SELECT c.code, COALESCE(c.reason_detail, '') FROM kb_test_cases c
WHERE c.product_id = ? AND c.epic_code = ? AND c.origin = 'local' AND c.removed_at IS NULL AND COALESCE(c.story_code, '') = ''
AND COALESCE(c.scenario, '') <> ''
AND NOT EXISTS (SELECT 1 FROM kb_publications p WHERE p.product_id = c.product_id AND p.entity_type = 'test_case' AND p.local_code = c.code AND p.state IN (`+openStates+`))
ORDER BY c.created_at, c.id`, pid, epic)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	byCode := map[string]*AutoStory{}
	var order []string
	for rs.Next() {
		var code, detail string
		if err := rs.Scan(&code, &detail); err != nil {
			return nil, err
		}
		key, text := autoStoryGroup(epic, detail)
		sc := AutoStoryCode(pid, epic, key)
		a := byCode[sc]
		if a == nil {
			a = &AutoStory{Code: sc, Text: text}
			byCode[sc] = a
			order = append(order, sc)
		}
		a.Cases = append(a.Cases, code)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	rs.Close()
	out := make([]AutoStory, 0, len(order))
	for _, c := range order {
		a := byCode[c]
		a.Exists = s.activeExists(ctx, queryRower{s.DB}, pid, TypeStory, a.Code)
		out = append(out, *a)
	}
	return out, nil
}

// AttachAutoStories creates (or reuses) the story draft of each group of story-less draft cases of
// the epic and points the cases at it, in one transaction. It returns what it did.
func (s *Syncer) AttachAutoStories(ctx context.Context, pid int, epic, userID string) ([]AutoStory, error) {
	plan, err := s.PlanAutoStories(ctx, pid, epic)
	if err != nil || len(plan) == 0 {
		return plan, err
	}
	err = s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		for _, a := range plan {
			if !a.Exists {
				b := StoryBody{Code: a.Code, EpicCode: epic, Text: a.Text}
				if err := s.validateStory(ctx, tx, pid, &b); err != nil {
					return err
				}
				if err := s.writeStory(ctx, tx, pid, b, userID, true); err != nil {
					return err
				}
			}
			for _, c := range a.Cases {
				if err := s.setCaseStory(ctx, tx, pid, c, a.Code, epic); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// setCaseStory points one local draft case at a story and its epic, and refreshes its content hash.
func (s *Syncer) setCaseStory(ctx context.Context, tx *sql.Tx, pid int, code, story, epic string) error {
	var c TestCase
	var spec []byte
	var auto int
	err := tx.QueryRowContext(ctx, `SELECT epic_code, COALESCE(scenario, ''), polarity, level, priority, status, automated, spec_paths, COALESCE(reason_category, ''), COALESCE(reason_detail, '')
FROM kb_test_cases WHERE product_id = ? AND code = ? AND origin = 'local' FOR UPDATE`, pid, code).
		Scan(&c.EpicCode, &c.Scenario, &c.Polarity, &c.Level, &c.Priority, &c.Status, &auto, &spec, &c.ReasonCategory, &c.ReasonDetail)
	if err != nil {
		return err
	}
	_ = json.Unmarshal(spec, &c.SpecPaths)
	c.Code, c.StoryCode, c.EpicCode, c.Automated = code, story, epic, auto == 1
	r := testCaseRow(c)
	_, err = tx.ExecContext(ctx, `UPDATE kb_test_cases SET story_code = ?, epic_code = ?, content_hash = ? WHERE product_id = ? AND code = ? AND origin = 'local'`, story, epic, r.hash(), pid, code)
	return err
}

// DraftPreview is one draft of an epic as a publish would see it.
type DraftPreview struct {
	Type      string `json:"type"`
	Code      string `json:"code"`
	StoryCode string `json:"story_code,omitempty"`
	// AutoStory is the story draft a story-less case will get on publish.
	AutoStory   string `json:"auto_story,omitempty"`
	Publishable bool   `json:"publishable"`
	Blocker     string `json:"blocker,omitempty"`
	Locked      bool   `json:"locked,omitempty"`
}

// PublishPreview lists every draft of the epic with what a publish would do with it.
type PublishPreview struct {
	Epic        string         `json:"epic_code"`
	Drafts      []DraftPreview `json:"drafts"`
	AutoStories []AutoStory    `json:"auto_stories"`
	Publishable int            `json:"publishable"`
}

// PreviewPublish is the read-only view behind GET knowledge/publish/preview.
func (s *Syncer) PreviewPublish(ctx context.Context, pid int, epic string) (*PublishPreview, error) {
	set, err := s.CollectDrafts(ctx, pid, epic)
	if err != nil {
		return nil, err
	}
	plan, err := s.PlanAutoStories(ctx, pid, epic)
	if err != nil {
		return nil, err
	}
	auto := map[string]string{}
	for _, a := range plan {
		for _, c := range a.Cases {
			auto[c] = a.Code
		}
	}
	out := &PublishPreview{Epic: epic, Drafts: []DraftPreview{}, AutoStories: plan}
	if out.AutoStories == nil {
		out.AutoStories = []AutoStory{}
	}
	seen := map[string]bool{}
	for _, st := range set.Stories {
		out.Drafts = append(out.Drafts, DraftPreview{Type: TypeStory, Code: st.LocalCode, Publishable: true})
		seen[TypeStory+st.LocalCode] = true
	}
	for _, c := range set.Cases {
		out.Drafts = append(out.Drafts, DraftPreview{Type: TypeTestCase, Code: c.LocalCode, StoryCode: c.StoryRef, Publishable: true})
		seen[TypeTestCase+c.LocalCode] = true
	}
	for _, b := range set.Blockers {
		d := DraftPreview{Type: b.Type, Code: b.Code, Blocker: b.Msg}
		if sc, ok := auto[b.Code]; ok && b.Type == TypeTestCase {
			d.AutoStory, d.Blocker, d.Publishable = sc, "", true
		}
		out.Drafts = append(out.Drafts, d)
		seen[b.Type+b.Code] = true
	}
	// Drafts in an open publication: shown as locked.
	for _, t := range []string{TypeStory, TypeTestCase} {
		rs, err := s.DB.Query(ctx, `SELECT local_code FROM kb_publications WHERE product_id = ? AND epic_code = ? AND entity_type = ? AND state IN (`+openStates+`) ORDER BY id`, pid, epic, t)
		if err != nil {
			return nil, err
		}
		for rs.Next() {
			var c string
			if err := rs.Scan(&c); err != nil {
				rs.Close()
				return nil, err
			}
			if !seen[t+c] {
				out.Drafts = append(out.Drafts, DraftPreview{Type: t, Code: c, Locked: true, Blocker: "already in an open publication"})
				seen[t+c] = true
			}
		}
		rs.Close()
	}
	for _, d := range out.Drafts {
		if d.Publishable {
			out.Publishable++
		}
	}
	return out, nil
}
