package knowledge

import (
	"errors"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/ai"
)

// Switching AI off during a run stops it without counting the fields as failed.
func TestTranslatorAbortsWhenAIIsSwitchedOff(t *testing.T) {
	e := newTrEnv(t)
	e.tr.cfg.BatchFields = 1
	e.ai.reply = func([]batchIn) (string, error) { return "", ai.ErrDisabled }
	e.sync(t)
	last := mustStatus(t, e)["last_run"].(Item)
	if last["status"] != "failed" || e.ai.calls != 1 || last["error"] != ai.ErrDisabled.Error() {
		t.Fatalf("run: %+v calls %d", last, e.ai.calls)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM kb_translation_failures`); n != 0 {
		t.Fatalf("%d fields were marked failed", n)
	}
	if err := e.tr.disabledErr(); !errors.Is(err, ErrTranslationDisabled) {
		t.Fatalf("a chatter without a switch gives %v", err)
	}
}
