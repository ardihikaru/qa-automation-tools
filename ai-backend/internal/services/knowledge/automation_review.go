package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// BlockerKinds is the closed list of what can stop a test case from being automated
// (CASE_AUTOMATION_BLOCKERS.md).
var BlockerKinds = []string{"role", "credential", "data", "unsafe", "external", "defect", "not_deployed",
	"dependency", "environment", "tooling", "unclear", "decision"}

const (
	maxBlockers        = 12
	maxBlockerRef      = 100
	maxBlockerDetail   = 300
	maxAutomationBatch = 500
)

// CaseBlocker is one reason a test case cannot be automated now.
type CaseBlocker struct {
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Detail string `json:"detail"`
}

// AutomationReviewBody is the PUT .../automation-review body. Blockers must be present: a list
// (empty = reviewed, nothing blocks it) or null (remove the review).
type AutomationReviewBody struct {
	Blockers json.RawMessage `json:"blockers"`
}

// AutomationReviewsBody is the POST test-cases/automation-reviews body.
type AutomationReviewsBody struct {
	Reviews []struct {
		Code     string        `json:"code"`
		Blockers []CaseBlocker `json:"blockers"`
	} `json:"reviews"`
}

// cleanBlockers trims and checks a list; the result is never nil.
func cleanBlockers(in []CaseBlocker) ([]CaseBlocker, error) {
	if len(in) > maxBlockers {
		return nil, badInput("a test case can have at most %d blockers", maxBlockers)
	}
	out := make([]CaseBlocker, 0, len(in))
	seen := map[CaseBlocker]bool{}
	for _, b := range in {
		b.Ref, b.Detail = strings.TrimSpace(b.Ref), strings.TrimSpace(b.Detail)
		if !contains(BlockerKinds, b.Kind) {
			return nil, badInput("blocker kind must be one of %s", strings.Join(BlockerKinds, ", "))
		}
		if b.Detail == "" || utf8.RuneCountInString(b.Detail) > maxBlockerDetail {
			return nil, badInput("a blocker needs a detail of 1 to %d characters", maxBlockerDetail)
		}
		if utf8.RuneCountInString(b.Ref) > maxBlockerRef {
			return nil, badInput("a blocker ref must be at most %d characters", maxBlockerRef)
		}
		if !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out, nil
}

// PutAutomationReview replaces (or, with null, removes) the automation review of one live test case.
func (s *Syncer) PutAutomationReview(ctx context.Context, pid int, code, userID, userName string, b AutomationReviewBody) (Item, error) {
	if !CodeRe.MatchString(code) {
		return nil, ErrNotFound
	}
	if len(b.Blockers) == 0 {
		return nil, badInput("blockers is required (a list or null)")
	}
	if string(b.Blockers) == "null" {
		if err := s.productExists(ctx, pid); err != nil {
			return nil, err
		}
		_, err := s.DB.Exec(ctx, `DELETE FROM kb_case_automation_reviews WHERE product_id = ? AND case_code = ?`, pid, code)
		return nil, err
	}
	var list []CaseBlocker
	if err := json.Unmarshal(b.Blockers, &list); err != nil {
		return nil, badInput("blockers must be a list of {kind, ref, detail}")
	}
	_, missing, err := s.saveAutomationReviews(ctx, pid, userID, userName, map[string][]CaseBlocker{code: list})
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, ErrNotFound
	}
	item := Item{"code": code}
	if err := s.attachAutomationReview(ctx, pid, []Item{item}); err != nil {
		return nil, err
	}
	out, _ := item["automation_review"].(Item)
	return out, nil
}

// PutAutomationReviews stores up to 500 reviews in one transaction. Unknown or removed codes are
// reported in `missing` and change nothing.
func (s *Syncer) PutAutomationReviews(ctx context.Context, pid int, userID, userName string, b AutomationReviewsBody) (Item, error) {
	if len(b.Reviews) == 0 || len(b.Reviews) > maxAutomationBatch {
		return nil, badInput("reviews must hold 1 to %d items", maxAutomationBatch)
	}
	m := map[string][]CaseBlocker{}
	for _, r := range b.Reviews {
		if !CodeRe.MatchString(r.Code) {
			return nil, badInput("invalid test case code")
		}
		if _, dup := m[r.Code]; dup {
			return nil, badInput("%s is listed twice", r.Code)
		}
		if r.Blockers == nil {
			return nil, badInput("%s: blockers must be a list", r.Code)
		}
		m[r.Code] = r.Blockers
	}
	saved, missing, err := s.saveAutomationReviews(ctx, pid, userID, userName, m)
	if err != nil {
		return nil, err
	}
	return Item{"saved": saved, "missing": missing}, nil
}

func (s *Syncer) saveAutomationReviews(ctx context.Context, pid int, userID, userName string, m map[string][]CaseBlocker) (int, []string, error) {
	if err := s.productExists(ctx, pid); err != nil {
		return 0, nil, err
	}
	raw := map[string]string{}
	for code, list := range m {
		clean, err := cleanBlockers(list)
		if err != nil {
			return 0, nil, err
		}
		j, err := json.Marshal(clean)
		if err != nil {
			return 0, nil, err
		}
		raw[code] = string(j)
	}
	if r := []rune(userName); len(r) > 191 {
		userName = string(r[:191])
	}
	now := time.Now().UTC().Truncate(time.Second)
	saved, missing := 0, []string{}
	err := s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		for _, code := range slices.Sorted(maps.Keys(raw)) {
			var x int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM kb_test_cases WHERE product_id = ? AND code = ? AND removed_at IS NULL`, pid, code).Scan(&x)
			if err == sql.ErrNoRows {
				missing = append(missing, code)
				continue
			}
			if err != nil {
				return err
			}
			// scenario_hash is what the reviewer judged: a later text change makes the review stale.
			if _, err := tx.ExecContext(ctx, `INSERT INTO kb_case_automation_reviews (product_id, case_code, blockers, scenario_hash, reviewed_by, reviewed_by_name, reviewed_at)
SELECT t.product_id, t.code, ?, SHA2(COALESCE(t.scenario, ''), 256), ?, ?, ? FROM kb_test_cases t WHERE t.product_id = ? AND t.code = ?
ON DUPLICATE KEY UPDATE blockers = VALUES(blockers), scenario_hash = VALUES(scenario_hash), reviewed_by = VALUES(reviewed_by), reviewed_by_name = VALUES(reviewed_by_name), reviewed_at = VALUES(reviewed_at)`,
				raw[code], userID, userName, now, pid, code); err != nil {
				return err
			}
			saved++
		}
		return nil
	})
	return saved, missing, err
}

// attachAutomationReview sets item["automation_review"] (an Item or nil) on test case items. An
// automated case has none: its blockers are history.
func (s *Syncer) attachAutomationReview(ctx context.Context, pid int, items []Item) error {
	byCode := map[string]Item{}
	for start := 0; start < len(items); start += 500 {
		end := min(start+500, len(items))
		args := []any{pid}
		for _, it := range items[start:end] {
			args = append(args, it["code"])
		}
		rs, err := s.DB.Query(ctx, `SELECT r.case_code, r.blockers, r.reviewed_by_name, r.reviewed_at, r.scenario_hash <> SHA2(COALESCE(t.scenario, ''), 256)
FROM kb_case_automation_reviews r JOIN kb_test_cases t ON t.product_id = r.product_id AND t.code = r.case_code
WHERE t.automated = 0 AND r.product_id = ? AND r.case_code IN (`+inList(end-start)+`)`, args...)
		if err != nil {
			return err
		}
		for rs.Next() {
			var code, blockers, name string
			var at time.Time
			var stale bool
			if err := rs.Scan(&code, &blockers, &name, &at, &stale); err != nil {
				rs.Close()
				return err
			}
			byCode[code] = Item{"blockers": json.RawMessage(blockers), "reviewed_by_name": name,
				"reviewed_at": at.UTC().Format(time.RFC3339), "stale": stale}
		}
		err = rs.Err()
		rs.Close()
		if err != nil {
			return err
		}
	}
	for _, it := range items {
		code, _ := it["code"].(string)
		if v, ok := byCode[code]; ok {
			it["automation_review"] = v
		} else {
			it["automation_review"] = nil
		}
	}
	return nil
}

// blockerFilter turns ?blocker= (any, none, unreviewed or a kind) into a WHERE fragment on
// kb_test_cases t. Every value looks at cases that are not automated.
func blockerFilter(v string) (string, []any, error) {
	const exists = "EXISTS (SELECT 1 FROM kb_case_automation_reviews r WHERE r.product_id = t.product_id AND r.case_code = t.code"
	switch {
	case v == "":
		return "", nil, nil
	case v == "any":
		return "t.automated = 0 AND " + exists + " AND JSON_LENGTH(r.blockers) > 0)", nil, nil
	case v == "none":
		return "t.automated = 0 AND " + exists + " AND JSON_LENGTH(r.blockers) = 0)", nil, nil
	case v == "unreviewed":
		return "t.automated = 0 AND NOT " + exists + ")", nil, nil
	case contains(BlockerKinds, v):
		return "t.automated = 0 AND " + exists + " AND JSON_CONTAINS(r.blockers, JSON_OBJECT('kind', ?)))", []any{v}, nil
	}
	return "", nil, badInput("blocker must be any, none, unreviewed or one of %s", strings.Join(BlockerKinds, ", "))
}
