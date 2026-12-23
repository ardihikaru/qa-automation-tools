package db

import (
	"strings"
	"testing"
)

func TestParseSkipIf(t *testing.T) {
	cases := []struct {
		name, in, query string
		ok              bool
	}{
		{"plain", "SELECT 1", "", false},
		{"alter", "ALTER TABLE t ADD COLUMN c INT", "", false},
		{"guard", "-- skip-if: SELECT 1\nALTER TABLE t", "SELECT 1", true},
		{"leading blank lines and spaces", "\n\n  \t-- skip-if:   SELECT 2  \nALTER", "SELECT 2", true},
		{"bom", "\ufeff-- skip-if: SELECT 3\nX", "SELECT 3", true},
		{"bom then blank", "\ufeff\n-- skip-if: SELECT 3\nX", "SELECT 3", true},
		{"crlf", "-- skip-if: SELECT 4\r\nX", "SELECT 4", true},
		{"upper case is not a directive", "-- SKIP-IF: SELECT 1\nX", "", false},
		{"no space after dashes", "--skip-if: SELECT 1\nX", "", false},
		{"two spaces after dashes", "--  skip-if: SELECT 1\nX", "", false},
		{"empty query", "-- skip-if:\nX", "", true},
		{"empty query spaces", "-- skip-if:   \nX", "", true},
		{"only the first line counts", "-- other comment\n-- skip-if: SELECT 1\nX", "", false},
		{"no newline", "-- skip-if: SELECT 5", "SELECT 5", true},
	}
	for _, c := range cases {
		q, ok := parseSkipIf(c.in)
		if q != c.query || ok != c.ok {
			t.Errorf("%s: got (%q,%v) want (%q,%v)", c.name, q, ok, c.query, c.ok)
		}
	}
}

// TestGuardedMigrationsAreKnown pins which entries carry a skip-if guard: only the automation-role
// ALTER and the two PRODUCT_KNOWLEDGE_SYNC entries (knowledge_format ALTER, one-time seed), in that order.
func TestGuardedMigrationsAreKnown(t *testing.T) {
	want := []string{
		"ADD COLUMN is_automation",
		"ADD COLUMN knowledge_format",
		"INSERT INTO product_settings (product_id, knowledge_format)",
		"ALTER TABLE kb_annotations MODIFY entity_type",
		"ALTER TABLE skills ADD COLUMN product_id",
		"ADD COLUMN gaos_integrated",
		"ADD COLUMN gaos_push_requested_at",
		"ADD COLUMN answer_source",                               // HISTORY_ANSWER.md
		"ADD COLUMN prod_since",                                  // MODULE_CHECKLIST_EXPORT.md (PROD scope)
		"ADD COLUMN dev_period",                                  // MODULE_CHECKLIST_EXPORT.md (Amendment 2)
		"ALTER TABLE users ADD COLUMN language",                  // KNOWLEDGE_TRANSLATION.md
		"ALTER TABLE ai_conversations MODIFY kind VARCHAR(16)",   // KNOWLEDGE_TRANSLATION.md (translation kind)
		"ALTER TABLE product_repos ADD COLUMN sub_dir",           // MONOREPO_AND_GIT_HOSTS.md
		"ALTER TABLE kb_syncs ADD COLUMN sub_dir",                // MONOREPO_AND_GIT_HOSTS.md
		"ALTER TABLE kb_catalog_edits MODIFY COLUMN entity_type", // KNOWLEDGE_AUTHORING.md
		"ALTER TABLE kb_stories ADD COLUMN description",          // KNOWLEDGE_AUTHORING.md
		"CREATE TABLE IF NOT EXISTS config_values",               // CONFIGURATION_AND_SECRETS.md
		"CREATE TABLE IF NOT EXISTS config_audit",                // CONFIGURATION_AND_SECRETS.md
		"ALTER TABLE pw_runs ADD COLUMN executor_run_id",         // PLAYWRIGHT_HTML_REPORT.md section 14
		"CREATE TABLE IF NOT EXISTS ai_profiles",                 // AI Profiles (single-gate fallback chains)
		"CREATE TABLE IF NOT EXISTS executor_workers",            // Multi-VM Playwright executor workers
		"CREATE TABLE IF NOT EXISTS case_run_evidences",          // Local .webm video evidence storage
		"ALTER TABLE ai_messages ADD COLUMN call_id",             // AI_CONVERSATIONS.md (request-reply status)
	}
	var got []string
	for _, m := range migrations {
		if _, ok := parseSkipIf(m); ok {
			got = append(got, m)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("want %d guarded entries, got %d", len(want), len(got))
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Errorf("guarded entry %d does not contain %q", i, w)
		}
	}
}

func TestSummarizeSkipsDirective(t *testing.T) {
	got := summarize("-- skip-if: SELECT 1\nALTER TABLE product_repos ADD COLUMN x INT")
	if got != "ALTER TABLE product_repos ADD COLUMN x INT" {
		t.Fatalf("got %q", got)
	}
	if got := summarize("\n  \n  CREATE TABLE a (x INT)\nmore"); got != "CREATE TABLE a (x INT)" {
		t.Fatalf("plain: %q", got)
	}
	if got := summarize("-- not a directive\nX"); got != "-- not a directive" {
		t.Fatalf("other comment: %q", got)
	}
	if got := summarize("\ufeff-- skip-if: SELECT 1\nSELECT 2"); got != "SELECT 2" {
		t.Fatalf("bom: %q", got)
	}
}
