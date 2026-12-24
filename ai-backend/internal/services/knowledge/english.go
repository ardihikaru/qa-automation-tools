package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// English is the language of the catalogue, so a draft's text column must hold English. A person's
// save is converted while they wait (draft_lang.go). A save that cannot wait for the model (GAOS
// proposals carry no language; an "English" save while the model is down) is stored as it came and
// converted here, in the background. Until then the draft cannot be published (collectDrafts).

var (
	// quotedRe is what may stay Indonesian inside English text: quoted labels, code, URLs.
	quotedRe    = regexp.MustCompile("`[^`]*`" + `|"[^"\n]*"|“[^”\n]*”|\B'[^'\n]*'\B|\{[^}\n]*\}|https?://\S+`)
	textLineRe  = regexp.MustCompile(`(?i)\n|<br\s*/?>`)
	plainWordRe = regexp.MustCompile(`[A-Za-z]+`)

	idWords = wordSet(`yang dan tidak dengan untuk dari ke di pada saat atau dalam oleh sudah belum tanpa setelah sebelum
ketika maka jika bila adalah akan bisa dapat harus hanya semua setiap satu sebagai karena agar juga lebih tetap masih sedang
telah ini itu para bagi serta namun tapi tetapi sampai hingga melalui terhadap antara secara seperti`)
	// Given, When and Then are not here: they are keywords and stay English in an Indonesian text.
	enWords = wordSet(`the a an of and or to in on is are be with without for from by that this it its at as not no only after
before into has have was were does do which who whose every each one than but if can cannot shows opens`)
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// looksIndonesian reports whether a line of text reads as Indonesian: outside quoted labels it has
// more Indonesian function words than English ones. It works without a model, so it can guard a
// publish. The translator's source_lang cannot: it says "mixed" for English that names Indonesian
// screens.
func looksIndonesian(text string) bool {
	for _, line := range textLineRe.Split(text, -1) {
		id, en := 0, 0
		for _, w := range plainWordRe.FindAllString(quotedRe.ReplaceAllString(line, " "), -1) {
			w = strings.ToLower(w)
			if idWords[w] {
				id++
			} else if enWords[w] {
				en++
			}
		}
		if id > en {
			return true
		}
	}
	return false
}

// notEnglishMsg is the publish blocker of a draft whose text is Indonesian.
const notEnglishMsg = " is still Indonesian; the QA tool converts it to English in the background. If it stays blocked, edit the draft and write it in English (put screen labels in quotes)"

// englishRetry is how long a draft whose conversion failed waits before the model is asked again.
const englishRetry = 6 * time.Hour

type nonEnglishDraft struct{ et, code, text string }

func (n nonEnglishDraft) key(pid int) string {
	return fmt.Sprintf("%d/%s/%s/%s", pid, n.et, n.code, textHash(n.text))
}

// nonEnglishDrafts lists the drafts whose stored text is Indonesian, except those in an open publication.
func (s *Syncer) nonEnglishDrafts(ctx context.Context, pid int) ([]nonEnglishDraft, error) {
	var out []nonEnglishDraft
	for et, col := range map[string]string{TypeStory: "text", TypeTestCase: "scenario"} {
		rs, err := s.DB.Query(ctx, fmt.Sprintf(`SELECT code, %s FROM %s t WHERE product_id = ? AND origin = 'local' AND removed_at IS NULL AND %s IS NOT NULL
AND NOT EXISTS (SELECT 1 FROM kb_publications p WHERE p.product_id = t.product_id AND p.entity_type = ? AND p.local_code = t.code AND p.state IN (`+openStates+`))
ORDER BY id`, col, tables[et].name, col), pid, et)
		if err != nil {
			return nil, err
		}
		for rs.Next() {
			n := nonEnglishDraft{et: et}
			if err := rs.Scan(&n.code, &n.text); err != nil {
				rs.Close()
				return nil, err
			}
			if looksIndonesian(n.text) {
				out = append(out, n)
			}
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// storeEnglish replaces a draft's text with its English conversion and keeps the text it had as the
// Indonesian original. It does nothing when the draft changed or was published in the meantime.
func (s *Syncer) storeEnglish(ctx context.Context, pid int, n nonEnglishDraft, english, srcLang string) error {
	return s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		var held *ConflictError
		if err := s.lockDraft(ctx, tx, pid, n.et, n.code); errors.Is(err, ErrNotFound) || errors.As(err, &held) {
			return nil
		} else if err != nil {
			return err
		}
		o := &draftOriginal{field: "scenario", text: n.text, srcLang: srcLang}
		var res sql.Result
		var err error
		if n.et == TypeStory {
			o.field = "text"
			res, err = tx.ExecContext(ctx, `UPDATE kb_stories SET text = ? WHERE product_id = ? AND code = ? AND origin = 'local' AND BINARY text = BINARY ?`, english, pid, n.code, n.text)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE kb_test_cases SET scenario = ? WHERE product_id = ? AND code = ? AND origin = 'local' AND BINARY scenario = BINARY ?`, english, pid, n.code, n.text)
		}
		if err != nil {
			return err
		}
		if c, err := res.RowsAffected(); err != nil || c == 0 {
			return err
		}
		if err := s.rehashDraft(ctx, tx, pid, n.et, n.code); err != nil {
			return err
		}
		return s.storeDraftOriginal(ctx, tx, pid, n.et, n.code, english, o)
	})
}

// rehashDraft recomputes the content hash of a draft from its stored row.
func (s *Syncer) rehashDraft(ctx context.Context, tx *sql.Tx, pid int, et, code string) error {
	if et == TypeTestCase {
		var story, epic string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(story_code, ''), epic_code FROM kb_test_cases WHERE product_id = ? AND code = ?`, pid, code).Scan(&story, &epic); err != nil {
			return err
		}
		return s.setCaseStory(ctx, tx, pid, code, story, epic)
	}
	var epic, text string
	if err := tx.QueryRowContext(ctx, `SELECT epic_code, text FROM kb_stories WHERE product_id = ? AND code = ?`, pid, code).Scan(&epic, &text); err != nil {
		return err
	}
	st := Story{Code: code, EpicCode: epic, Text: text}
	rs, err := tx.QueryContext(ctx, `SELECT feature_code FROM kb_story_features WHERE product_id = ? AND story_code = ?`, pid, code)
	if err != nil {
		return err
	}
	for rs.Next() {
		var f string
		if err := rs.Scan(&f); err != nil {
			rs.Close()
			return err
		}
		st.FeatureCodes = append(st.FeatureCodes, f)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return err
	}
	r := storyRow(st)
	_, err = tx.ExecContext(ctx, `UPDATE kb_stories SET content_hash = ? WHERE product_id = ? AND code = ?`, r.hash(), pid, code)
	return err
}

// toEnglish converts the given drafts one after another. A draft the model cannot convert keeps its
// text, stays unpublishable, and is tried again after englishRetry.
func (t *Translator) toEnglish(pid int, drafts []nonEnglishDraft) {
	select {
	case t.sem <- struct{}{}:
		defer func() { <-t.sem }()
	case <-t.ctx.Done():
		return
	}
	done := 0
	for _, n := range drafts {
		if t.ctx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(t.ctx, 3*time.Minute)
		// Declared Indonesian: the model is asked again when it takes the text for English.
		en, src, err := t.draftToEnglish(ctx, pid, n.text, LangID)
		if err == nil && len(en) > maxText {
			err = fmt.Errorf("the conversion is too long")
		}
		if err == nil && looksIndonesian(en) {
			err = fmt.Errorf("the conversion still reads as Indonesian")
		}
		if err == nil {
			err = t.s.storeEnglish(ctx, pid, n, en, src)
		}
		cancel()
		if err != nil {
			t.mu.Lock()
			t.englishFailed[n.key(pid)] = t.now()
			t.mu.Unlock()
			log.Printf("knowledge: product %d: draft %s could not be converted to English: %v", pid, n.code, err)
			continue
		}
		done++
	}
	log.Printf("knowledge: product %d: converted %d of %d Indonesian draft(s) to English", pid, done, len(drafts))
}

// ConvertPending starts a background run for every product that has a draft waiting for its English
// text (server start: the drafts stored before this check existed, or while the model was down).
func (t *Translator) ConvertPending(ctx context.Context) {
	if !t.Enabled() {
		return
	}
	rs, err := t.s.DB.Query(ctx, `SELECT product_id FROM kb_stories WHERE origin = 'local' UNION SELECT product_id FROM kb_test_cases WHERE origin = 'local'`)
	if err != nil {
		log.Printf("knowledge: looking for Indonesian drafts: %v", err)
		return
	}
	var pids []int
	for rs.Next() {
		var pid int
		if rs.Scan(&pid) == nil {
			pids = append(pids, pid)
		}
	}
	rs.Close()
	for _, pid := range pids {
		if due, err := t.dueForEnglish(ctx, pid); err != nil {
			log.Printf("knowledge: product %d: looking for Indonesian drafts: %v", pid, err)
		} else if len(due) > 0 {
			t.Trigger(pid)
		}
	}
}

// dueForEnglish is nonEnglishDrafts without those that failed within englishRetry.
func (t *Translator) dueForEnglish(ctx context.Context, pid int) ([]nonEnglishDraft, error) {
	all, err := t.s.nonEnglishDrafts(ctx, pid)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var due []nonEnglishDraft
	for _, n := range all {
		if at, ok := t.englishFailed[n.key(pid)]; ok && t.now().Sub(at) < englishRetry {
			continue
		}
		due = append(due, n)
	}
	return due, nil
}
