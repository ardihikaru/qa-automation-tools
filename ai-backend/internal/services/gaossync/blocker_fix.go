package gaossync

// On-demand GAOS handoff for BLOCKED automation jobs:
//   - mode "defect": POST /products/{pid}/qa/defects (triggers GAOS Defect Triage & Autofix)
//   - mode "inbox":  POST /products/{pid}/inbox (creates an idempotent GAOS Inbox card)
// Both modes also mint a read-only tokenized GAOS view link via POST /products/{pid}/readonly-links
// (degrading gracefully to WebURL() if the target GAOS predates readonly-links).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	BlockerModeDefect = "defect"
	BlockerModeInbox  = "inbox"

	// GAOS Inbox validator caps (gaos/dashboard/api_inbox.go:76-94).
	gaosInboxTitleMax    = 120
	gaosInboxQuestionMax = 500
	gaosInboxContextMax  = 3950 // GAOS enforces <= 4000 runes
)

func clipInboxRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max-1 {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteRune('…')
	return b.String()
}

// BlockerFixInput is the job context forwarded to GAOS when an operator clicks "Trigger Fix in GAOS".
type BlockerFixInput struct {
	Mode          string
	JobID         string
	CaseCode      string
	Level         string
	SpecPath      string
	BlockedReason string
	Prompt        string
	Branch        string
	PRURL         string
	JobURL        string
}

// BlockerFixResult is returned to the dashboard after dispatching a blocker to GAOS.
type BlockerFixResult struct {
	Mode           string `json:"mode"`
	GAOSProductID  string `json:"gaos_product_id"`
	TargetID       string `json:"target_id"`
	ReadOnlyURL    string `json:"readonly_url"`
	WebURL         string `json:"web_url"`
	Applied        int    `json:"applied,omitempty"`
	RejectedReason string `json:"rejected_reason,omitempty"`
}

// BlockerOptionRetry is the first option of a blocker's Inbox question. Answering with it starts a
// new automation job for the case (api/job_gaos_fix_answer.go).
const BlockerOptionRetry = "Fixed — ready to retry"

type readOnlyLinkReq struct {
	Kind     string `json:"kind"`
	TargetID string `json:"targetId"`
	TTLHours int    `json:"ttlHours"`
	// Answer asks for a link that can also answer the inbox item, once (GAOS v0.137.0).
	Answer bool `json:"answer,omitempty"`
}

type readOnlyLinkResp struct {
	URL       string `json:"url"`
	ExpiresAt int64  `json:"expiresAt"`
}

// MintReadOnlyLink asks GAOS for an HMAC-signed read-only view URL for one item.
// If the GAOS server does not support /readonly-links yet (404/405), it returns ("", nil)
// so callers can fall back cleanly to WebURL().
func (s *Syncer) MintReadOnlyLink(ctx context.Context, gaosPID, kind, targetID string, ttlHours int) (string, error) {
	return s.mintLink(ctx, gaosPID, kind, targetID, ttlHours, false)
}

// MintAnswerLink asks GAOS for a link to an open inbox item that can also answer it, once, without
// a login: whoever holds the link can decide the question, so hand it only to people who may. A
// GAOS that does not know the request, or refuses it (the item is closed, or is not this client's),
// gives the read-only link instead.
func (s *Syncer) MintAnswerLink(ctx context.Context, gaosPID, targetID string, ttlHours int) (string, error) {
	u, err := s.mintLink(ctx, gaosPID, "inbox", targetID, ttlHours, true)
	var f *Failure
	if errors.As(err, &f) && f.Status >= 400 && f.Status < 500 {
		return s.mintLink(ctx, gaosPID, "inbox", targetID, ttlHours, false)
	}
	return u, err
}

func (s *Syncer) mintLink(ctx context.Context, gaosPID, kind, targetID string, ttlHours int, answer bool) (string, error) {
	if s == nil || !s.configured || s.cl == nil {
		return "", ErrNotConfigured
	}
	if !ValidProductID(gaosPID) || strings.TrimSpace(targetID) == "" {
		return "", errors.New("bad GAOS product or target id")
	}
	if ttlHours <= 0 {
		ttlHours = 168
	}
	var out readOnlyLinkResp
	path := fmt.Sprintf("/products/%s/readonly-links", url.PathEscape(gaosPID))
	if f := s.cl.post(ctx, path, "readonly-link", readOnlyLinkReq{
		Kind:     kind,
		TargetID: targetID,
		TTLHours: ttlHours,
		Answer:   answer,
	}, &out); f != nil {
		if f.Status == http.StatusNotFound || f.Status == http.StatusMethodNotAllowed {
			return "", nil
		}
		return "", f
	}
	return strings.TrimSpace(out.URL), nil
}

// ProductGAOSID resolves a product's linked GAOS product id (e.g. "p-6") from product_settings.
func (s *Syncer) ProductGAOSID(ctx context.Context, productID int) (string, error) {
	return s.loadGAOSProduct(ctx, productID)
}

// loadGAOSProduct resolves a product's GAOS link from product_settings.
func (s *Syncer) loadGAOSProduct(ctx context.Context, productID int) (string, error) {
	if s == nil || !s.configured || s.cl == nil {
		return "", ErrNotConfigured
	}
	if s.db == nil {
		return "", errors.New("database unavailable")
	}
	var integrated bool
	var gaosPID sql.NullString
	err := s.db.QueryRow(ctx,
		`SELECT COALESCE(gaos_integrated, 0), gaos_product_id FROM product_settings WHERE product_id = ?`,
		productID,
	).Scan(&integrated, &gaosPID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotIntegrated
		}
		return "", err
	}
	pid := strings.TrimSpace(gaosPID.String)
	if !integrated || !ValidProductID(pid) {
		return "", ErrNotIntegrated
	}
	return pid, nil
}

// TriggerBlockerFix dispatches a blocked job to GAOS (defect Autofix or Inbox) and mints a read-only link.
func (s *Syncer) TriggerBlockerFix(ctx context.Context, productID int, in BlockerFixInput) (*BlockerFixResult, error) {
	gaosPID, err := s.loadGAOSProduct(ctx, productID)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != BlockerModeDefect && mode != BlockerModeInbox {
		return nil, fmt.Errorf("mode must be %q or %q", BlockerModeDefect, BlockerModeInbox)
	}
	webURL := s.WebURL()

	if mode == BlockerModeInbox {
		extID := "qa-blocked-" + strings.TrimSpace(in.JobID)
		if len(extID) > 80 {
			extID = extID[:80]
		}
		title := "Blocked job " + in.JobID
		if in.CaseCode != "" {
			title = fmt.Sprintf("Blocked: %s (%s)", in.CaseCode, in.JobID)
		}
		title = clipInboxRunes(strings.Join(strings.Fields(title), " "), gaosInboxTitleMax)

		fullReason := strings.TrimSpace(in.BlockedReason)
		if fullReason == "" {
			fullReason = "An automation role answered BLOCKED and needs a person or agent to resolve it."
		}
		question := clipInboxRunes(fullReason, gaosInboxQuestionMax)

		var ctxParts []string
		if in.JobURL != "" {
			ctxParts = append(ctxParts, "Job: "+in.JobURL)
		}
		if in.PRURL != "" {
			ctxParts = append(ctxParts, "PR: "+in.PRURL)
		}
		if in.Branch != "" {
			ctxParts = append(ctxParts, "Branch: "+in.Branch)
		}
		if utf8.RuneCountInString(fullReason) > gaosInboxQuestionMax {
			ctxParts = append(ctxParts, "Full blocked reason:\n"+fullReason)
		}
		if p := strings.TrimSpace(in.Prompt); p != "" {
			ctxParts = append(ctxParts, p)
		}
		ctxText := clipInboxRunes(strings.Join(ctxParts, "\n"), gaosInboxContextMax)
		_, err := s.CreateInboxItem(ctx, gaosPID, InboxCreate{
			ExternalID: extID,
			Title:      title,
			Question:   question,
			Context:    ctxText,
			Options: []InboxOption{
				{Label: BlockerOptionRetry, Description: "The blocker is resolved; start a new automation job."},
				{Label: "Mark case blocked", Description: "Keep the case marked blocked in the test catalog."},
				{Label: "Escalate to engineering", Description: "Needs a product or environment fix before automation."},
			},
			ExpiresInHours: 168,
		})
		if err != nil {
			return nil, err
		}
		roURL, _ := s.MintAnswerLink(ctx, gaosPID, extID, 168)
		if roURL == "" {
			roURL = webURL
		}
		return &BlockerFixResult{
			Mode:          BlockerModeInbox,
			GAOSProductID: gaosPID,
			TargetID:      extID,
			ReadOnlyURL:   roURL,
			WebURL:        webURL,
			Applied:       1,
		}, nil
	}

	// mode == "defect": push to POST /products/{pid}/qa/defects.
	caseID := strings.TrimSpace(in.CaseCode)
	if caseID == "" {
		return nil, errors.New("case_code is required for defect mode")
	}
	level := strings.ToUpper(strings.TrimSpace(in.Level))
	if level == "" {
		level = "GQL"
	}
	autoType := AutomationType(level)
	if autoType == "" {
		autoType = "be"
	}
	spec := strings.TrimSpace(in.SpecPath)
	backend := BackendKind(spec)
	if backend == "" && level == "GQL" {
		backend = "graphql"
	}
	title := fmt.Sprintf("Blocked: %s", caseID)
	if r := strings.TrimSpace(in.BlockedReason); r != "" {
		first := strings.SplitN(r, "\n", 2)[0]
		if len(first) > 160 {
			first = first[:160]
		}
		title = first
	}
	excerpt := strings.TrimSpace(in.BlockedReason)
	if in.Prompt != "" {
		excerpt = excerpt + "\n\n" + strings.TrimSpace(in.Prompt)
	}
	if len(excerpt) > maxExcerpt {
		excerpt = excerpt[:maxExcerpt]
	}

	var resp defectsResponse
	path := fmt.Sprintf("/products/%s/qa/defects", url.PathEscape(gaosPID))
	body := defectsBody{
		Source: "push",
		Items: []defectItem{{
			CaseID:         caseID,
			Kind:           "fail",
			Level:          level,
			AutomationType: autoType,
			Backend:        backend,
			TargetRepos:    []string{},
			Operations:     []string{},
			Spec:           spec,
			Title:          title,
			Excerpt:        excerpt,
			RunRef:         in.JobID,
			RunAt:          time.Now().UTC().Unix(),
		}},
	}
	if f := s.cl.post(ctx, path, "defects", body, &resp); f != nil {
		return nil, f
	}
	res := &BlockerFixResult{
		Mode:          BlockerModeDefect,
		GAOSProductID: gaosPID,
		TargetID:      caseID,
		WebURL:        webURL,
	}
	if resp.Applied != nil {
		res.Applied = *resp.Applied
	}
	if resp.Rejected != nil && len(*resp.Rejected) > 0 {
		res.RejectedReason = (*resp.Rejected)[0].Reason
	}
	roURL, _ := s.MintReadOnlyLink(ctx, gaosPID, "defect", caseID, 168)
	if roURL == "" {
		roURL = webURL
	}
	res.ReadOnlyURL = roURL
	return res, nil
}
