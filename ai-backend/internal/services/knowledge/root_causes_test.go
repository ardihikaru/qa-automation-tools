package knowledge

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLooksIndonesian(t *testing.T) {
	for _, s := range []string{
		"Setelah migrasi mapping alergi, daftar usulan kode alergi berisi tepat 9 kode aktif",
		"Tab 'Mapping Alergi' tidak terlihat oleh non-admin dan URL langsung dialihkan\n\nGiven a signed-in user, when the tab bar renders, then the tab is not there",
		"Dialog Mapping Alergi menolak simpan tanpa kode SNOMED aktif terpilih",
		"The list is shown to the user<br>Given data sudah tersimpan, When dibuka, Then tampil dengan benar",
	} {
		if !looksIndonesian(s) {
			t.Errorf("not seen as Indonesian: %q", s)
		}
	}
	for _, s := range []string{
		"", "Login",
		`Status Kirim 'Sudah terkirim & sukses' on ServiceRequest lists only successfully mapped rows`,
		"Buat laporan dari chart creates a linked report-builder entry",
		`Given the "Data yang tidak dan belum terkirim untuk pasien" tab, when it opens, then the rows are listed`,
		"Then the toast `data sudah berubah dan tidak bisa disimpan` is shown",
		"The user's name is not in the patient's list",
	} {
		if looksIndonesian(s) {
			t.Errorf("English seen as Indonesian: %q", s)
		}
	}
}

// ---------------------------------------------------------------- one submit, one story

func composeBody(key string) ComposeSubmit {
	return ComposeSubmit{SubmitKey: key, EpicCode: "OUT", Text: "As a clerk I search", FeatureCodes: []string{"A01.01"},
		NewCases: []ComposeCase{{Scenario: "Given a name, when searching, then it is found", Polarity: "+", Level: "API", Priority: "P1"}}}
}

func TestComposeSubmitTwiceMakesOneStory(t *testing.T) {
	e := newPubEnv(t, "")
	ctx := context.Background()
	const key = "0123456789abcdef0123456789abcdef"
	drafts := func() (int, int) {
		return e.count(t, `SELECT COUNT(*) FROM kb_stories WHERE product_id = ? AND origin = 'local'`, e.pid),
			e.count(t, `SELECT COUNT(*) FROM kb_test_cases WHERE product_id = ? AND origin = 'local'`, e.pid)
	}
	// Five attempts at the same time, as from a retry that overlaps a slow first request.
	codes := make([]string, 5)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			it, err := e.s.SubmitComposedStory(ctx, e.pid, "", composeBody(key))
			if err != nil {
				t.Errorf("attempt %d: %v", i, err)
				return
			}
			codes[i], _ = it["code"].(string)
		}()
	}
	wg.Wait()
	for _, c := range codes {
		if c == "" || c != codes[0] {
			t.Fatalf("codes differ: %v", codes)
		}
	}
	if s, c := drafts(); s != 1 || c != 1 {
		t.Fatalf("%d stories and %d cases, want 1 and 1", s, c)
	}
	// Changed after the lost answer: nothing is created, and the person is told.
	b := composeBody(key)
	b.Text = "As a clerk I search faster"
	var conflict *ConflictError
	if _, err := e.s.SubmitComposedStory(ctx, e.pid, "", b); !errors.As(err, &conflict) || !strings.Contains(conflict.Msg, codes[0]) {
		t.Fatalf("changed content: %v", err)
	}
	// A refused submit does not use up its key.
	bad := composeBody("ffffffffffffffffffffffffffffffff")
	bad.EpicCode = "NOPE"
	if _, err := e.s.SubmitComposedStory(ctx, e.pid, "", bad); err == nil {
		t.Fatal("unknown epic accepted")
	}
	bad.EpicCode = "OUT"
	if it, err := e.s.SubmitComposedStory(ctx, e.pid, "", bad); err != nil || it["code"] == codes[0] {
		t.Fatalf("another composer must make its own story: %v %v", it["code"], err)
	}
	// Deleted since: said so, not made again.
	e.exec(t, `DELETE FROM kb_test_cases WHERE product_id = ? AND story_code = ?`, e.pid, codes[0])
	if err := e.s.DeleteDraft(ctx, e.pid, TypeStory, codes[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.SubmitComposedStory(ctx, e.pid, "", composeBody(key)); !errors.As(err, &conflict) {
		t.Fatalf("deleted story: %v", err)
	}
	if _, err := e.s.SubmitComposedStory(ctx, e.pid, "", composeBody("short")); err == nil {
		t.Fatal("bad key accepted")
	}
}

// ---------------------------------------------------------------- drafts of an open pull request

const lockPR = "https://github.com/o/r/pull/9"

// publishDraft stores L-S1 with L-C1 and puts them in an open pull request.
func publishDraft(t *testing.T, e *pubEnv) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeStory, "", "", story("L-S1", "As a clerk I search", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "", "", tcase("L-C1", "L-S1", "Given a, when b, then c", "")); err != nil {
		t.Fatal(err)
	}
	set, err := e.s.CollectDrafts(ctx, e.pid, "OUT")
	if err != nil || len(set.Stories) != 1 || len(set.Cases) != 1 {
		t.Fatalf("collect: %+v %v", set, err)
	}
	for _, err := range []error{
		e.s.QueuePublication(ctx, e.pid, "job-l", "", set),
		e.s.PublicationRunning(ctx, "job-l"),
		e.s.PublicationAssign(ctx, "job-l", "qa-auto/kb-out-1", []CodePair{{TypeStory, "L-S1", "US-OUT-03"}, {TypeTestCase, "L-C1", "TC-OUT-003"}}),
		e.s.PublicationOpened(ctx, "job-l", lockPR),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestDraftInOpenPRCannotLoseEdits(t *testing.T) {
	e := newPubEnv(t, "")
	ctx := context.Background()
	publishDraft(t, e)
	pr := &fakePR{state: map[string]string{lockPR: "OPEN"}}
	e.s.PRs = pr
	locked := func(what string, err error) {
		t.Helper()
		var c *ConflictError
		if !errors.As(err, &c) || !strings.Contains(c.Msg, lockPR) {
			t.Fatalf("%s: %v, want a conflict that names the pull request", what, err)
		}
	}
	_, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "L-C1", "", tcase("L-C1", "L-S1", "Given a, when b, then d", ""))
	locked("edit case", err)
	_, err = e.s.SaveDraft(ctx, e.pid, TypeStory, "L-S1", "", story("L-S1", "changed", ""))
	locked("edit story", err)
	locked("delete case", e.s.DeleteDraft(ctx, e.pid, TypeTestCase, "L-C1"))
	// The check under the row lock holds on its own (a publish that starts during a slow conversion).
	n := nonEnglishDraft{TypeTestCase, "L-C1", "Given a, when b, then c"}
	if err := e.s.storeEnglish(ctx, e.pid, n, "changed", "id"); err != nil {
		t.Fatal(err)
	}
	if e.count(t, `SELECT COUNT(*) FROM kb_test_cases WHERE product_id = ? AND code = 'L-C1' AND scenario = 'Given a, when b, then c'`, e.pid) != 1 {
		t.Fatal("a draft in an open pull request changed")
	}
	// The description never goes to the repo and follows the story, so it stays editable.
	if _, err := e.s.UpdateStoryDetails(ctx, e.pid, "L-S1", "", StoryDetailsBody{Lang: "en", Description: "note"}); err != nil {
		t.Fatal(err)
	}
	// Closed on the host: the next edit finds out by itself, without a sync.
	pr.state[lockPR] = "CLOSED"
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "L-C1", "", tcase("L-C1", "L-S1", "Given a, when b, then d", "")); err != nil {
		t.Fatalf("closed pull request: %v", err)
	}
	if set, _ := e.s.CollectDrafts(ctx, e.pid, "OUT"); len(set.Stories) != 1 || len(set.Cases) != 1 {
		t.Fatalf("after the close: %+v", set)
	}
}

// A draft the reviewer took out of the pull request is freed by the first sync after the merge.
func TestDraftDroppedFromMergedPRIsReleased(t *testing.T) {
	e := newPubEnv(t, "")
	ctx := context.Background()
	publishDraft(t, e)
	pr := &fakePR{state: map[string]string{lockPR: "MERGED"}, mergedAt: time.Now().UTC().Format(time.RFC3339)}
	e.repo.set("3333333333333333333333333333333333333333", map[string]string{"docs/modules/A-core.md": modA, "docs/test-catalog/svc/out.md": epic +
		"- **US-OUT-03** (A01.01) — As a clerk I search\n"})
	e.sync(t)
	state := func(code string) string {
		var s string
		if err := e.s.DB.QueryRow(ctx, `SELECT state FROM kb_publications WHERE product_id = ? AND local_code = ?`, e.pid, code).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	e.s.ReconcilePublications(ctx, e.pid, pr) // no sync is known to have started after the merge
	if state("L-S1") != PubMerged || state("L-C1") != PubPROpen {
		t.Fatalf("first reconcile: %s %s", state("L-S1"), state("L-C1"))
	}
	e.exec(t, `UPDATE kb_syncs SET started_at = DATE_ADD(UTC_TIMESTAMP(), INTERVAL 5 MINUTE) WHERE product_id = ?`, e.pid)
	e.s.ReconcilePublications(ctx, e.pid, pr)
	if state("L-C1") != PubFailed {
		t.Fatalf("dropped case: %s", state("L-C1"))
	}
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "L-C1", "", tcase("L-C1", "US-OUT-03", "Given a, when b, then d", "")); err != nil {
		t.Fatalf("the dropped draft must be editable: %v", err)
	}
}

// Edits race a publish: each is either in the drafts the job reads, or refused. None is accepted and
// missing from the pull request.
func TestEditRacingPublishIsPublishedOrRefused(t *testing.T) {
	e := newPubEnv(t, "")
	ctx := context.Background()
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "", "", tcase("L-C1", "US-OUT-01", "Given 0", "")); err != nil {
		t.Fatal(err)
	}
	for round := range 15 {
		set, err := e.s.CollectDrafts(ctx, e.pid, "OUT")
		if err != nil || len(set.Cases) != 1 {
			t.Fatalf("collect: %+v %v", set, err)
		}
		job := "job-race-" + string(rune('a'+round))
		text := "Given " + strings.Repeat("x", round+1) + " edited"
		var saveErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, saveErr = e.s.SaveDraft(ctx, e.pid, TypeTestCase, "L-C1", "", tcase("L-C1", "US-OUT-01", text, ""))
		}()
		time.Sleep(time.Duration(round%5) * time.Millisecond)
		if err := e.s.QueuePublication(ctx, e.pid, job, "", set); err != nil {
			t.Fatal(err)
		}
		got, err := e.s.JobDrafts(ctx, e.pid, "OUT", job)
		if err != nil || len(got.Cases) != 1 {
			t.Fatalf("job drafts: %+v %v", got, err)
		}
		wg.Wait()
		var c *ConflictError
		if saveErr != nil && !errors.As(saveErr, &c) {
			t.Fatal(saveErr)
		}
		if (saveErr == nil) != (got.Cases[0].Scenario == text) {
			t.Fatalf("round %d: save error %v, but the job publishes %q", round, saveErr, got.Cases[0].Scenario)
		}
		if err := e.s.PublicationFailed(ctx, job, "test"); err != nil {
			t.Fatal(err)
		}
	}
}

// ---------------------------------------------------------------- Indonesian drafts

func TestIndonesianDraftIsConvertedBeforePublish(t *testing.T) {
	e := newPubEnv(t, "claude-haiku-5-5")
	ctx := context.Background()
	const idTitle, enTitle = "Non-admin ditolak di semua operasi dan tidak bisa menyimpan", "Non-admins are refused on every operation and cannot save"
	const rest = "\n\nGiven a non-administrator token, when each operation is called, then it is refused"
	down := true
	e.chat.reply = func(text string, _ int) (string, error) {
		if down {
			return "", errors.New("model down")
		}
		return jsonReply("mixed", strings.Replace(text, idTitle, enTitle, 1)), nil
	}
	tr := e.s.drafts
	now := time.Now()
	tr.now = func() time.Time { return now }
	// As GAOS sends it: no language, and the save does not wait for the model.
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "", "", tcase("L-G1", "US-OUT-01", idTitle+rest, "")); err != nil || e.chat.calls != 0 {
		t.Fatalf("save: %v, %d calls", err, e.chat.calls)
	}
	blocked := func() bool {
		t.Helper()
		set, err := e.s.CollectDrafts(ctx, e.pid, "OUT")
		if err != nil {
			t.Fatal(err)
		}
		return len(set.Cases) == 0 && len(set.Blockers) == 1 && strings.Contains(set.Blockers[0].Msg, "Indonesian")
	}
	run := func() {
		t.Helper()
		if _, err := tr.start(ctx, e.pid, "sync", false, false); err != nil {
			t.Fatal(err)
		}
		tr.Wait()
	}
	run()
	if !blocked() {
		t.Fatal("an unconverted draft must be a blocker")
	}
	// It is not asked again at once, only after englishRetry.
	down = false
	run()
	if !blocked() {
		t.Fatal("a failed conversion must wait before it is tried again")
	}
	now = now.Add(englishRetry + time.Minute)
	var before string
	_ = e.s.DB.QueryRow(ctx, `SELECT content_hash FROM kb_test_cases WHERE product_id = ? AND code = 'L-G1'`, e.pid).Scan(&before)
	run()
	var scenario, hash, orig, state string
	if err := e.s.DB.QueryRow(ctx, `SELECT c.scenario, c.content_hash, t.text, t.state FROM kb_test_cases c JOIN kb_translations t ON t.product_id = c.product_id AND t.code = c.code AND t.field = 'scenario'
WHERE c.product_id = ? AND c.code = 'L-G1'`, e.pid).Scan(&scenario, &hash, &orig, &state); err != nil {
		t.Fatal(err)
	}
	if scenario != enTitle+rest || orig != idTitle+rest || state != "original" || hash == before {
		t.Fatalf("converted: %q original %q state %s", scenario, orig, state)
	}
	if set, _ := e.s.CollectDrafts(ctx, e.pid, "OUT"); len(set.Cases) != 1 {
		t.Fatalf("a converted draft must be publishable: %+v", set)
	}
	calls := e.chat.calls
	run()
	if e.chat.calls != calls {
		t.Fatal("English drafts must not be sent again")
	}
}

// The server start finds drafts stored before the check existed; a story keeps its features' hash.
func TestConvertPendingAtStart(t *testing.T) {
	e := newPubEnv(t, "claude-haiku-5-5")
	ctx := context.Background()
	const en = "As a clerk I want to search for patients"
	e.chat.reply = func(string, int) (string, error) { return jsonReply("id", en), nil }
	if _, err := e.s.SaveDraft(ctx, e.pid, TypeStory, "", "", story("L-S1", "Sebagai petugas saya ingin mencari pasien dengan cepat", "")); err != nil {
		t.Fatal(err)
	}
	e.s.drafts.ConvertPending(ctx)
	e.s.drafts.Wait()
	want := storyRow(Story{Code: "L-S1", EpicCode: "OUT", Text: en, FeatureCodes: []string{"A01.01"}})
	if e.count(t, `SELECT COUNT(*) FROM kb_stories WHERE product_id = ? AND code = 'L-S1' AND text = ? AND content_hash = ?`, e.pid, en, want.hash()) != 1 {
		t.Fatal("the story was not converted, or its hash is wrong")
	}
}
