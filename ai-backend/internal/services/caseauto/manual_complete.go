package caseauto

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// StepManualComplete is the event step of Set Complete (CASE_MANUAL_COMPLETE.md).
const StepManualComplete = "manual-complete"

// ManualRun is the passed/failed/skipped count of the job's last recorded staging run.
type ManualRun struct {
	// Passed is the number of tests that passed (pw_runs.expected).
	Passed int
	// Failed is the number of tests that failed (pw_runs.unexpected).
	Failed int
	// Skipped is the number of tests that were skipped (pw_runs.skipped).
	Skipped int
}

// ManualComplete is the input of CompleteManually: who completes the job, when, the last run,
// and the files the branch adds or modifies over the base, taken before any rebase.
type ManualComplete struct {
	// By is the username of the person who pressed Set Complete.
	By string
	// At is when Set Complete was pressed.
	At time.Time
	// LastRun is the result of the job's last recorded run on staging (it did not pass).
	LastRun ManualRun
	// BranchFiles are the project-relative files the branch adds or modifies over origin/<base>,
	// computed after Prepare and before the rebase (CASE_MANUAL_COMPLETE.md §5.2).
	BranchFiles []string
}

// runLine is the one-line staging result of the last run, in Bahasa Indonesia.
func (r ManualRun) runLine() string {
	// The run never passed: say so next to the counts.
	return fmt.Sprintf("Run terakhir di staging: %d passed, %d failed, %d skipped (tidak lulus).", r.Passed, r.Failed, r.Skipped)
}

// manualBody is the pull request body of a job completed by hand (CASE_MANUAL_COMPLETE.md §5.1).
// The draft body cannot be read back, so it is rebuilt from what the job recorded.
func manualBody(job Job, mc ManualComplete) string {
	// Build the body line by line.
	var b strings.Builder
	// Header: the case and its scenario.
	fmt.Fprintf(&b, "## Test case %s\n\n%s\n\n", job.Case.Code, firstLine(job.Case.Scenario))
	// Who completed it by hand, and when.
	fmt.Fprintf(&b, "Ditandai **complete secara manual** oleh %s pada %s.\n\n", mc.By, mc.At.UTC().Format(time.RFC3339))
	// The spec the job wrote.
	if job.SpecPath != "" {
		fmt.Fprintf(&b, "Spec: `%s`\n\n", job.SpecPath)
	}
	// The last staging run, which did not pass.
	b.WriteString(mc.LastRun.runLine() + "\n\n")
	// Ask for a careful review: no person reviewed the change before.
	b.WriteString("Review hasilnya sebelum merge; tidak ada orang yang me-review perubahan ini sebelumnya.\n")
	// Link back to the job page.
	if job.JobURL != "" {
		fmt.Fprintf(&b, "\nJob: %s\n", job.JobURL)
	}
	// Keep the body within GitHub's limit.
	return Clip(b.String(), maxPRBody)
}

// manualReadyComment is the ready comment of a job completed by hand (CASE_MANUAL_COMPLETE.md §5.3).
func manualReadyComment(job Job, mc ManualComplete) string {
	// Build the comment line by line.
	var b strings.Builder
	// Who completed it, and that the run did not pass.
	fmt.Fprintf(&b, "✅ Test case **%s** ditandai complete secara manual oleh %s. Spec sudah dibuat. %s Review hasilnya sebelum merge.\n\n",
		job.Case.Code, mc.By, mc.LastRun.runLine())
	// Link back to the job page.
	if job.JobURL != "" {
		fmt.Fprintf(&b, "Job: %s\n", job.JobURL)
	}
	// The same squash note as the ready comment of a passing job.
	fmt.Fprintf(&b, "\nSaat squash-merge manual, hapus prefix `%s` dari judul commit.", strings.TrimSpace(ReadyTitlePrefix))
	return b.String()
}

// manualGiveUpComment is the pull request comment when Set Complete cannot resolve a conflict.
func manualGiveUpComment(job Job, ws Workspace, reason string) string {
	// Explain the outcome, then the manual steps of conflictComment.
	return fmt.Sprintf("Set Complete tidak bisa menyelesaikan conflict dengan `%[1]s`: %[2]s\n\n"+
		"Pull request tetap draft dan job tetap failed. Untuk menyelesaikannya secara manual:\n"+
		"```sh\ngit fetch origin && git switch %[3]s\ngit rebase origin/%[1]s   # resolve, git add, git rebase --continue\n"+
		"git push --force-with-lease\ngh pr ready\n```\nJob: %[4]s",
		ws.Base, reason, job.Branch, job.JobURL)
}

// manualConflictJob is the conflict job of Set Complete (CASE_MANUAL_COMPLETE.md §5.2). The v1/v2
// run state (validation options, role rules, policy) is gone after a failure, so only the
// session's generic checks apply, and the merge is pushed without a spec run.
func (m *Machine) manualConflictJob(job Job, mc ManualComplete, commented *bool) *conflictJob {
	// The branch's files, taken before the rebase: during the rebase a diff is empty.
	files := slices.Clone(mc.BranchFiles)
	return &conflictJob{
		// The squashed commit carries the final title.
		message: m.draftTitle(job),
		// The spec guards against a reply that drops the job's test.
		specPath: job.SpecPath,
		// No generated file is rendered without the model.
		render: func(context.Context, ConflictFile) ([]byte, bool, error) { return nil, false, nil },
		// Only a file the branch itself adds or modifies may be merged by the model.
		writable: func(path string) error {
			if !slices.Contains(files, path) {
				return fmt.Errorf("%s is not a file of the job's branch", path)
			}
			return nil
		},
		// No role rules: the session's own checks (paths, markers, size, redaction) still run.
		check: func([]GeneratedFile, map[string]ConflictFile) error { return nil },
		// No coding policy in the prompt.
		policy: func([]string) string { return "" },
		// The merge is pushed without a run.
		noRerun: true,
		// The give-up comment says Set Complete failed, and records that it was posted.
		giveUp: func(job Job, ws Workspace, reason string) string {
			*commented = true
			return manualGiveUpComment(job, ws, reason)
		},
	}
}

// CompleteManually marks the draft pull request of a failed job ready by hand
// (CASE_MANUAL_COMPLETE.md §5): the branch is rebased onto origin/<base> and force-pushed with a
// lease, a conflict is resolved by the model without a spec run, and the pull request gets the
// ready title, labels, body and comment. job.ReusePRURL must be the draft's URL. It returns the
// pull request URL and the pushed head; an error means the pull request is not ready, and the
// reason is already commented on it (except when ctx ended).
func (m *Machine) CompleteManually(ctx context.Context, job Job, ws Workspace, mc ManualComplete) (url, pushedSHA string, err error) {
	// The draft pull request is the one to complete.
	if job.ReusePRURL == "" {
		return "", "", errors.New("the job has no draft pull request")
	}
	// Marking ready needs the draft operations of the repo adapter.
	d, ok := m.Repo.(PRDrafter)
	if !ok {
		return "", "", errors.New("the automation repo cannot mark a pull request ready")
	}
	// Start from the draft directly: no AutoPR check, no "continuing" event, no reset of the draft.
	m.cp = &checkpointer{ws: ws, prURL: job.ReusePRURL, draft: true}
	// Keep the last warn of the pull request step: it is the reason of a not-ready outcome.
	var lastWarn string
	m.onWarn = func(step, msg string) {
		if step == StepPR {
			lastWarn = msg
		}
	}
	// Remove the hook when done: the machine may be reused by tests.
	defer func() { m.onWarn = nil }()
	// Announce the start.
	m.ev(ctx, job, "info", StepManualComplete, "Set Complete by "+mc.By+": rebasing "+job.Branch+" onto origin/"+ws.Base+" and marking "+job.ReusePRURL+" ready")
	// The conflict job flags a give-up comment, so only one comment is posted.
	commented := false
	cj := m.manualConflictJob(job, mc, &commented)
	// Rebase, resolve a conflict if any, force-push, and mark ready.
	body := func() string { return manualBody(job, mc) }
	url, ready, _, err := m.finalPR(ctx, job, ws, readyTitle(m.draftTitle(job)), body, cj)
	// A hard error (context ended or the pull request could not be used) is returned as it is.
	if err != nil {
		return "", "", err
	}
	// Not ready: the rebase failed, the conflict was not resolved, or ReadyPR failed.
	if !ready {
		// The reason: the last pull request warning, else a generic text.
		reason := lastWarn
		if reason == "" {
			reason = "the pull request could not be marked ready"
		}
		// Comment once, unless the give-up comment was already posted.
		if !commented {
			text := fmt.Sprintf("Set Complete gagal: %s\n\nPull request tetap draft dan job tetap failed. Job: %s", reason, job.JobURL)
			if cerr := d.CommentPR(context.WithoutCancel(ctx), ws, url, m.Redact.Redact(text)); cerr != nil {
				m.prWarn(ctx, job, "the Set Complete failure could not be commented on the pull request", cerr)
			}
		}
		return "", "", errors.New(reason)
	}
	// Record the pushed head; an error is only a warning, the pull request is ready.
	if hr, ok := m.Repo.(HeadReader); ok {
		if sha, herr := hr.HeadSHA(ctx, ws); herr == nil {
			pushedSHA = sha
		} else {
			m.ev(ctx, job, "warn", StepManualComplete, "the pushed head could not be read: "+herr.Error())
		}
	}
	// pr_state, labels and the manual ready comment.
	m.readySignalsWith(ctx, job, ws, url, manualReadyComment(job, mc))
	// Announce the outcome.
	m.ev(ctx, job, "info", StepManualComplete, "pull request marked ready by Set Complete: "+url)
	return url, pushedSHA, nil
}
