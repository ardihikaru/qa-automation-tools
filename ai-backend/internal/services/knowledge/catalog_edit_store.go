package knowledge

// Catalog editing, database part (docs/designs/CATALOG_EDITING.md): kb_catalog_edits rows (one per
// requested change, its state and pull request), the history of an entity, the ID originals of a
// change typed in Indonesian, and a sync that the job can wait for.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Catalog edit states (kb_catalog_edits.state).
const (
	EditQueued  = "queued"
	EditRunning = "running"
	EditMerged  = "merged"
	EditFailed  = "failed"
)

// ErrEditActive is the 409 of a second catalog edit while one is queued or running for the product.
var ErrEditActive = errors.New("a catalog edit is already queued or running for this product; wait for it to finish")

// CatalogEditRequest is the body of POST knowledge/catalog/edits.
type CatalogEditRequest struct {
	Kind       string         `json:"kind"`
	PartCode   string         `json:"part_code,omitempty"`
	ModuleCode string         `json:"module_code,omitempty"`
	Code       string         `json:"code,omitempty"`
	Name       string         `json:"name,omitempty"`
	Feature    *FeatureFields `json:"feature,omitempty"`
	Story      *StoryFields   `json:"story,omitempty"`
	Case       *CaseFields    `json:"test_case,omitempty"`
	Lang       string         `json:"lang,omitempty"`
}

// EntityType is the entity a kind changes.
func (r *CatalogEditRequest) EntityType() string {
	switch {
	case strings.HasPrefix(r.Kind, "module_"):
		return TypeModule
	case strings.HasPrefix(r.Kind, "submodule_"):
		return TypeSubmodule
	case r.Kind == EditStoryUpdate:
		return TypeStory
	case r.Kind == EditTestCaseUpdate:
		return TypeTestCase
	}
	return TypeFeature
}

// Edit turns the request into the renderer's input (Taken and Now are the job's).
func (r *CatalogEditRequest) Edit() CatalogEdit {
	e := CatalogEdit{Kind: r.Kind, PartCode: r.PartCode, ModuleCode: r.ModuleCode, Code: r.Code, Name: r.Name}
	if r.Feature != nil {
		e.Feature = *r.Feature
	}
	e.Story, e.Case = r.Story, r.Case
	return e
}

// Validate checks what can be checked without the repo; the renderer checks the rest.
func (r *CatalogEditRequest) Validate() error {
	if !contains(EditKinds, r.Kind) {
		return badInput("kind must be one of %s", strings.Join(EditKinds, ", "))
	}
	if r.Lang != "" && !ValidLang(r.Lang) {
		return badInput("lang must be en or id")
	}
	need := func(ok bool, msg string) error {
		if !ok {
			return badInput("%s", msg)
		}
		return nil
	}
	var err error
	switch r.Kind {
	case EditModuleCreate:
		err = need(partCodeRe.MatchString(r.PartCode), "part_code must be A, B, C or D")
	case EditModuleUpdate:
		err = need(moduleRe.MatchString(r.Code), "code must be a module code such as A01")
	case EditSubmoduleCreate, EditFeatureCreate:
		err = need(moduleRe.MatchString(r.ModuleCode), "module_code must be a module code such as A01")
	case EditSubmoduleUpdate:
		err = need(CodeRe.MatchString(r.Code) && strings.Contains(r.Code, "~"), "code must be a sub-module code")
	case EditFeatureUpdate, EditFeatureStatus:
		err = need(featureRe.MatchString(r.Code), "code must be a feature code such as A01.02")
	case EditStoryUpdate:
		err = need(storyIDRe.MatchString(r.Code), "code must be a published story code such as US-ABC-01 (edit a draft with PUT)")
		if err == nil {
			err = need(r.Story != nil, "story is required")
		}
		if err == nil {
			if e := r.Story.validate(); e != nil {
				return badInput("%s", e.Error())
			}
		}
	case EditTestCaseUpdate:
		err = need(caseIDRe.MatchString(r.Code), "code must be a published test case code such as TC-ABC-001 (edit a draft with PUT)")
		if err == nil {
			err = need(r.Case != nil, "test_case is required")
		}
		if err == nil {
			if e := r.Case.validate(); e != nil {
				return badInput("%s", e.Error())
			}
		}
	}
	if err != nil {
		return err
	}
	switch r.Kind {
	case EditModuleCreate, EditModuleUpdate, EditSubmoduleCreate, EditSubmoduleUpdate:
		if _, e := cellText("name", r.Name, true, 200); e != nil {
			return badInput("%s", e.Error())
		}
	}
	switch r.Kind {
	case EditSubmoduleCreate, EditFeatureCreate, EditFeatureUpdate:
		if r.Feature == nil {
			return badInput("feature is required")
		}
		f := *r.Feature
		if r.Kind == EditSubmoduleCreate {
			f.Submodule = r.Name
		}
		if e := f.validate(); e != nil {
			return badInput("%s", e.Error())
		}
	case EditFeatureStatus:
		if r.Feature == nil || !contains(ReleaseStatuses, r.Feature.Status) {
			return badInput("feature.status must be one of %s", strings.Join(ReleaseStatuses, ", "))
		}
	}
	return nil
}

// translatable lists the free-text fields of the request: name, sub-module, feature name and notes.
func (r *CatalogEditRequest) translatable() map[string]*string {
	out := map[string]*string{}
	if r.Name != "" {
		out["name"] = &r.Name
	}
	if r.Feature != nil {
		if r.Feature.Name != "" {
			out["feature.name"] = &r.Feature.Name
		}
		if r.Feature.Notes != "" {
			out["feature.notes"] = &r.Feature.Notes
		}
		if r.Feature.Submodule != "" {
			out["feature.submodule"] = &r.Feature.Submodule
		}
	}
	if r.Story != nil && r.Story.Text != "" {
		out["story.text"] = &r.Story.Text
	}
	if r.Case != nil && r.Case.Scenario != "" {
		out["test_case.scenario"] = &r.Case.Scenario
	}
	return out
}

// multiline fields keep their line breaks (a story text or a scenario, written with <br>).
var multiline = map[string]bool{"story.text": true, "test_case.scenario": true}

// ConvertCatalogEdit rewrites the free text of a request typed in Indonesian to English (the draft
// converter) and returns the typed text per field. lang en or empty: nothing is converted.
func (s *Syncer) ConvertCatalogEdit(ctx context.Context, pid int, r *CatalogEditRequest) (map[string]string, error) {
	if r.Lang != LangID {
		return nil, nil
	}
	if s.drafts == nil || !s.drafts.Enabled() {
		return nil, ErrTranslationDisabled
	}
	current, err := s.currentCatalogText(ctx, pid, r)
	if err != nil {
		return nil, err
	}
	orig := map[string]string{}
	for field, p := range r.translatable() {
		typed := strings.TrimSpace(*p)
		if typed == "" || typed == "—" {
			continue
		}
		if cur, ok := current[field]; ok && cur == typed {
			continue // unchanged: the form sends it back as stored, in whatever language the repo has it
		}
		cctx, cancel := context.WithTimeout(ctx, s.aiTimeout)
		en, src, err := s.drafts.draftToEnglish(cctx, pid, typed, LangID)
		cancel()
		if err != nil {
			return nil, err
		}
		if src == "en" {
			continue
		}
		if multiline[field] {
			*p = strings.TrimSpace(en)
		} else {
			*p = strings.Join(strings.Fields(en), " ") // one line: the catalogue cell
		}
		orig[field] = typed
	}
	return orig, nil
}

// currentCatalogText is the stored text of the fields an update may send back unchanged, keyed like
// translatable(): only what the user changed is converted (an unchanged Bahasa name in the repo
// must not be "translated" by an edit of the notes).
func (s *Syncer) currentCatalogText(ctx context.Context, pid int, r *CatalogEditRequest) (map[string]string, error) {
	out := map[string]string{}
	var err error
	switch r.Kind {
	case EditStoryUpdate:
		var text string
		err = s.DB.QueryRow(ctx, `SELECT COALESCE(text, '') FROM kb_stories WHERE product_id = ? AND code = ? AND removed_at IS NULL`, pid, r.Code).Scan(&text)
		out["story.text"] = strings.TrimSpace(text)
	case EditTestCaseUpdate:
		var sc string
		err = s.DB.QueryRow(ctx, `SELECT COALESCE(scenario, '') FROM kb_test_cases WHERE product_id = ? AND code = ? AND removed_at IS NULL`, pid, r.Code).Scan(&sc)
		out["test_case.scenario"] = strings.TrimSpace(sc)
	case EditFeatureUpdate:
		var name, notes, sub string
		err = s.DB.QueryRow(ctx, `SELECT f.name, COALESCE(f.notes, ''), COALESCE(sm.name, '') FROM kb_features f
LEFT JOIN kb_submodules sm ON sm.product_id = f.product_id AND sm.code = f.submodule_code
WHERE f.product_id = ? AND f.code = ? AND f.removed_at IS NULL`, pid, r.Code).Scan(&name, &notes, &sub)
		out["feature.name"], out["feature.notes"], out["feature.submodule"] = name, notes, sub
	case EditFeatureCreate:
		// Picking an existing sub-module sends its stored name: it is not new text.
		rs, qerr := s.DB.Query(ctx, `SELECT name FROM kb_submodules WHERE product_id = ? AND module_code = ? AND removed_at IS NULL`, pid, r.ModuleCode)
		if qerr != nil {
			return nil, qerr
		}
		defer rs.Close()
		for rs.Next() {
			var n string
			if err := rs.Scan(&n); err != nil {
				return nil, err
			}
			if r.Feature != nil && strings.EqualFold(strings.TrimSpace(r.Feature.Submodule), n) {
				out["feature.submodule"] = strings.TrimSpace(r.Feature.Submodule)
			}
		}
		return out, rs.Err()
	case EditModuleUpdate:
		var name string
		err = s.DB.QueryRow(ctx, `SELECT name FROM kb_modules WHERE product_id = ? AND code = ?`, pid, r.Code).Scan(&name)
		out["name"] = name
	case EditSubmoduleUpdate:
		var name string
		err = s.DB.QueryRow(ctx, `SELECT name FROM kb_submodules WHERE product_id = ? AND code = ?`, pid, r.Code).Scan(&name)
		out["name"] = name
	}
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]string{}, nil
	}
	return out, err
}

// CatalogEditRow is one kb_catalog_edits row as the API returns it.
type CatalogEditRow struct {
	ID            int64             `json:"id"`
	Kind          string            `json:"kind"`
	EntityType    string            `json:"entity_type"`
	EntityCode    string            `json:"entity_code"`
	OldCode       string            `json:"old_code"`
	State         string            `json:"state"`
	Error         string            `json:"error"`
	Lang          string            `json:"lang"`
	Request       json.RawMessage   `json:"request"`
	Before        map[string]string `json:"before"`
	After         map[string]string `json:"after"`
	Original      map[string]string `json:"original"`
	Branch        string            `json:"branch"`
	PRURL         string            `json:"pr_url"`
	MergeSHA      string            `json:"merge_sha"`
	JobID         string            `json:"job_id"`
	CreatedBy     string            `json:"created_by"`
	CreatedByName string            `json:"created_by_name"`
	CreatedAt     time.Time         `json:"created_at"`
	FinishedAt    *time.Time        `json:"finished_at"`
}

// QueueCatalogEdit stores a new edit (state queued) for jobID. One queued or running edit per product.
func (s *Syncer) QueueCatalogEdit(ctx context.Context, pid int, jobID, userID string, r *CatalogEditRequest, original map[string]string) (int64, error) {
	if err := s.productExists(ctx, pid); err != nil {
		return 0, err
	}
	if id, err := s.ActiveCatalogEditJob(ctx, pid); err != nil {
		return 0, err
	} else if id != "" {
		return 0, ErrEditActive
	}
	req, _ := json.Marshal(r)
	var orig any
	if len(original) > 0 {
		b, _ := json.Marshal(original)
		orig = string(b)
	}
	code := ""
	switch r.Kind {
	case EditModuleUpdate, EditSubmoduleUpdate, EditFeatureUpdate, EditFeatureStatus, EditStoryUpdate, EditTestCaseUpdate:
		code = r.Code
	}
	res, err := s.DB.Exec(ctx, `INSERT INTO kb_catalog_edits (product_id, kind, entity_type, entity_code, request, original, lang, job_id, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		pid, r.Kind, r.EntityType(), code, string(req), orig, r.Lang, jobID, nullIfEmpty(userID))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId(), nil
}

// ActiveCatalogEditJob returns the job id of a queued or running edit of the product, or "".
func (s *Syncer) ActiveCatalogEditJob(ctx context.Context, pid int) (string, error) {
	var id string
	err := s.DB.QueryRow(ctx, `SELECT job_id FROM kb_catalog_edits WHERE product_id = ? AND state IN ('queued','running') ORDER BY id LIMIT 1`, pid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// CatalogEditOfJob loads the edit of a job (its request, and the row id).
func (s *Syncer) CatalogEditOfJob(ctx context.Context, jobID string) (*CatalogEditRow, int, error) {
	var pid int
	var id int64
	if err := s.DB.QueryRow(ctx, `SELECT id, product_id FROM kb_catalog_edits WHERE job_id = ? ORDER BY id DESC LIMIT 1`, jobID).Scan(&id, &pid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	row, err := s.CatalogEdit(ctx, pid, id)
	return row, pid, err
}

func (s *Syncer) setEdit(ctx context.Context, jobID, set string, args ...any) error {
	args = append(args, jobID)
	_, err := s.DB.Exec(ctx, `UPDATE kb_catalog_edits SET `+set+` WHERE job_id = ?`, args...)
	return err
}

// CatalogEditRunning marks the edit of jobID running.
func (s *Syncer) CatalogEditRunning(ctx context.Context, jobID string) error {
	return s.setEdit(ctx, jobID, `state = 'running'`)
}

// CatalogEditRendered records what the renderer changed and the branch.
func (s *Syncer) CatalogEditRendered(ctx context.Context, jobID, branch string, r *CatalogEditResult) error {
	b, _ := json.Marshal(r.Before)
	a, _ := json.Marshal(r.After)
	return s.setEdit(ctx, jobID, `entity_type = ?, entity_code = ?, old_code = ?, before_json = ?, after_json = ?, branch = ?`,
		r.EntityType, r.Code, r.OldCode, string(b), string(a), branch)
}

// CatalogEditOpened records the pull request.
func (s *Syncer) CatalogEditOpened(ctx context.Context, jobID, prURL string) error {
	return s.setEdit(ctx, jobID, `pr_url = ?`, prURL)
}

// CatalogEditMerged marks the edit merged with its merge commit.
func (s *Syncer) CatalogEditMerged(ctx context.Context, jobID, sha string) error {
	return s.setEdit(ctx, jobID, `state = 'merged', merge_sha = ?, finished_at = UTC_TIMESTAMP(), error = ''`, sha)
}

// CatalogEditFailed marks the edit failed (a merged edit stays merged).
func (s *Syncer) CatalogEditFailed(ctx context.Context, jobID, msg string) error {
	_, err := s.DB.Exec(ctx, `UPDATE kb_catalog_edits SET state = 'failed', error = ?, finished_at = UTC_TIMESTAMP() WHERE job_id = ? AND state <> 'merged'`,
		clipRunes(msg, 1000), jobID)
	return err
}

// CatalogEditNote appends a note to the error column of a merged edit (a later step failed).
func (s *Syncer) CatalogEditNote(ctx context.Context, jobID, msg string) error {
	return s.setEdit(ctx, jobID, `error = ?`, clipRunes(msg, 1000))
}

const editCols = `e.id, e.kind, e.entity_type, e.entity_code, e.old_code, e.state, e.error, e.lang, e.request, e.before_json, e.after_json, e.original,
e.branch, e.pr_url, e.merge_sha, e.job_id, COALESCE(e.created_by, ''), COALESCE(NULLIF(u.full_name, ''), u.username, ''), e.created_at, e.finished_at`

func scanEdit(sc interface{ Scan(...any) error }) (*CatalogEditRow, error) {
	var r CatalogEditRow
	var req, before, after, orig []byte
	var fin sql.NullTime
	if err := sc.Scan(&r.ID, &r.Kind, &r.EntityType, &r.EntityCode, &r.OldCode, &r.State, &r.Error, &r.Lang, &req, &before, &after, &orig,
		&r.Branch, &r.PRURL, &r.MergeSHA, &r.JobID, &r.CreatedBy, &r.CreatedByName, &r.CreatedAt, &fin); err != nil {
		return nil, err
	}
	r.Request = json.RawMessage(req)
	_ = json.Unmarshal(before, &r.Before)
	_ = json.Unmarshal(after, &r.After)
	_ = json.Unmarshal(orig, &r.Original)
	if fin.Valid {
		r.FinishedAt = &fin.Time
	}
	return &r, nil
}

// CatalogEdit returns one edit of the product.
func (s *Syncer) CatalogEdit(ctx context.Context, pid int, id int64) (*CatalogEditRow, error) {
	r, err := scanEdit(s.DB.QueryRow(ctx, `SELECT `+editCols+` FROM kb_catalog_edits e LEFT JOIN users u ON u.id = e.created_by WHERE e.product_id = ? AND e.id = ?`, pid, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// CatalogEdits lists the edits of the product, newest first, optionally of one entity (a sub-module
// also by its code before a rename).
func (s *Syncer) CatalogEdits(ctx context.Context, pid int, entityType, code string, limit int) ([]CatalogEditRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + editCols + ` FROM kb_catalog_edits e LEFT JOIN users u ON u.id = e.created_by WHERE e.product_id = ?`
	args := []any{pid}
	if entityType != "" {
		q += ` AND e.entity_type = ?`
		args = append(args, entityType)
	}
	if code != "" {
		q += ` AND (e.entity_code = ? OR e.old_code = ? OR JSON_UNQUOTE(JSON_EXTRACT(e.after_json, '$.feature_code')) = ?)`
		args = append(args, code, code, code)
	}
	q += fmt.Sprintf(` ORDER BY e.id DESC LIMIT %d`, limit)
	rs, err := s.DB.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []CatalogEditRow{}
	for rs.Next() {
		r, err := scanEdit(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rs.Err()
}

// HistoryEntry is one change of an entity: an edit made here, or a status change a sync saw.
type HistoryEntry struct {
	Source     string            `json:"source"` // edit | sync
	At         time.Time         `json:"at"`
	EditID     int64             `json:"edit_id,omitempty"`
	Kind       string            `json:"kind,omitempty"`
	State      string            `json:"state,omitempty"`
	By         string            `json:"by,omitempty"`
	Before     map[string]string `json:"before,omitempty"`
	After      map[string]string `json:"after,omitempty"`
	PRURL      string            `json:"pr_url,omitempty"`
	MergeSHA   string            `json:"merge_sha,omitempty"`
	CommitSHA  string            `json:"commit_sha,omitempty"`
	SyncID     int64             `json:"sync_id,omitempty"`
	Status     string            `json:"status,omitempty"`
	PrevStatus string            `json:"prev_status,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// EntityHistory merges the edits of a module, sub-module or feature with the release status changes
// the syncs recorded for a feature, newest first.
func (s *Syncer) EntityHistory(ctx context.Context, pid int, entityType, code string, limit int) ([]HistoryEntry, error) {
	if entityType != TypeModule && entityType != TypeSubmodule && entityType != TypeFeature && entityType != TypeStory && entityType != TypeTestCase {
		return nil, badInput("history is kept for modules, sub-modules, features, stories and test cases")
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	edits, err := s.CatalogEdits(ctx, pid, "", code, limit)
	if err != nil {
		return nil, err
	}
	out := []HistoryEntry{}
	for _, e := range edits {
		if e.EntityType != entityType && !(entityType == TypeFeature && e.After["feature_code"] == code) {
			continue
		}
		at := e.CreatedAt
		if e.FinishedAt != nil {
			at = *e.FinishedAt
		}
		out = append(out, HistoryEntry{Source: "edit", At: at, EditID: e.ID, Kind: e.Kind, State: e.State, By: e.CreatedByName, Before: e.Before, After: e.After,
			PRURL: e.PRURL, MergeSHA: e.MergeSHA, Error: e.Error})
	}
	if entityType == TypeFeature {
		rs, err := s.DB.Query(ctx, `SELECT h.release_status, COALESCE(h.prev_status, ''), COALESCE(h.sync_id, 0), COALESCE(h.commit_sha, ''), h.changed_at
FROM kb_feature_status_history h WHERE h.product_id = ? AND h.feature_code = ? ORDER BY h.changed_at DESC, h.id DESC LIMIT ?`, pid, code, limit)
		if err != nil {
			return nil, err
		}
		for rs.Next() {
			var h HistoryEntry
			if err := rs.Scan(&h.Status, &h.PrevStatus, &h.SyncID, &h.CommitSHA, &h.At); err != nil {
				rs.Close()
				return nil, err
			}
			h.Source = "sync"
			out = append(out, h)
		}
		rs.Close()
	}
	// newest first
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].At.After(out[j-1].At); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// TakenCatalogCodes lists every module and feature code the product ever had (removed ones too).
func (s *Syncer) TakenCatalogCodes(ctx context.Context, pid int) ([]string, error) {
	var out []string
	for _, q := range []string{`SELECT code FROM kb_modules WHERE product_id = ?`, `SELECT code FROM kb_features WHERE product_id = ?`} {
		rs, err := s.DB.Query(ctx, q, pid)
		if err != nil {
			return nil, err
		}
		for rs.Next() {
			var c string
			if err := rs.Scan(&c); err != nil {
				rs.Close()
				return nil, err
			}
			out = append(out, c)
		}
		rs.Close()
	}
	return out, nil
}

// SyncAndWait runs a sync of the product and waits for it (up to ctx). It returns the sync's
// terminal status. A sync already running is waited for instead.
func (s *Syncer) SyncAndWait(ctx context.Context, pid int, userID string) (string, error) {
	id, done, err := s.start(ctx, pid, TriggerManual, userID)
	var running ErrRunning
	switch {
	case errors.As(err, &running):
		id = running.SyncID
	case err != nil:
		return "", err
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	for {
		var status string
		if err := s.DB.QueryRow(ctx, `SELECT status FROM kb_syncs WHERE id = ?`, id).Scan(&status); err != nil {
			return "", err
		}
		if status != "running" {
			return status, nil
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// StoreEditOriginals keeps the Indonesian text of a merged edit as the `original` ID translation of
// the fields it named, keyed to the codes the edit produced (after the sync has the rows).
func (s *Syncer) StoreEditOriginals(ctx context.Context, pid int, e *CatalogEditRow) error {
	if len(e.Original) == 0 || e.After == nil {
		return nil
	}
	type target struct{ et, code, field, english string }
	featureCode := e.EntityCode
	if fc := e.After["feature_code"]; fc != "" {
		featureCode = fc
	}
	module, _, _ := strings.Cut(featureCode, ".")
	targets := map[string]target{} // original key -> where it goes
	switch e.Kind {
	case EditModuleCreate, EditModuleUpdate, EditSubmoduleUpdate:
		targets["name"] = target{e.EntityType, e.EntityCode, "name", e.After["name"]}
	case EditSubmoduleCreate:
		targets["name"] = target{TypeSubmodule, e.EntityCode, "name", e.After["submodule"]}
	}
	switch e.Kind {
	case EditStoryUpdate:
		targets["story.text"] = target{TypeStory, e.EntityCode, "text", e.After["text"]}
	case EditTestCaseUpdate:
		targets["test_case.scenario"] = target{TypeTestCase, e.EntityCode, "scenario", e.After["scenario"]}
	default:
		targets["feature.name"] = target{TypeFeature, featureCode, "name", e.After["name"]}
		targets["feature.notes"] = target{TypeFeature, featureCode, "notes", e.After["notes"]}
		if sub := e.After["submodule"]; sub != "" && e.Kind != EditSubmoduleCreate {
			targets["feature.submodule"] = target{TypeSubmodule, submoduleCode(module, sub), "name", sub}
		}
	}
	model := ""
	if s.drafts != nil {
		model = s.drafts.Model()
	}
	for key, t := range targets {
		typed := e.Original[key]
		if typed == "" || t.code == "" || t.english == "" {
			continue
		}
		if _, err := s.DB.Exec(ctx, `INSERT INTO kb_translations (product_id, entity_type, code, field, lang, text, src_hash, source_lang, state, model, translated_at)
VALUES (?, ?, ?, ?, 'id', ?, ?, 'id', 'original', ?, UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE text = VALUES(text), src_hash = VALUES(src_hash), source_lang = VALUES(source_lang), state = 'original', model = VALUES(model), translated_at = VALUES(translated_at)`,
			pid, t.et, t.code, t.field, clipBytes(typed, maxText), textHash(t.english), clipRunes(model, 64)); err != nil {
			return err
		}
	}
	return nil
}

// attachUpdatedAt sets "updated_at" (UTC, when the row last changed) on feature items.
func (s *Syncer) attachUpdatedAt(ctx context.Context, pid int, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	rs, err := s.DB.Query(ctx, `SELECT code, updated_at FROM kb_features WHERE product_id = ?`, pid)
	if err != nil {
		return err
	}
	defer rs.Close()
	at := map[string]time.Time{}
	for rs.Next() {
		var c string
		var t sql.NullTime
		if err := rs.Scan(&c, &t); err != nil {
			return err
		}
		if t.Valid {
			at[c] = t.Time.UTC()
		}
	}
	if err := rs.Err(); err != nil {
		return err
	}
	for _, it := range items {
		if c, ok := it["code"].(string); ok {
			if t, ok := at[c]; ok {
				it["updated_at"] = t
			} else {
				it["updated_at"] = nil
			}
		}
	}
	return nil
}

// FailOrphanedCatalogEdits fails the edits a previous process left queued or running (their jobs are
// failed by FailOrphanedJobs): the PR, if one was opened, is linked on the row; check it by hand.
func (s *Syncer) FailOrphanedCatalogEdits(ctx context.Context) error {
	if s == nil || s.DB == nil {
		return nil
	}
	_, err := s.DB.Exec(ctx, `UPDATE kb_catalog_edits SET state = 'failed', error = 'the server restarted during this edit; if a pull request is linked, check it', finished_at = UTC_TIMESTAMP() WHERE state IN ('queued','running')`)
	return err
}
