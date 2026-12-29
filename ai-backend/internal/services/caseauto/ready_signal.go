package caseauto

// CASE_AUTO_PR.md §3.2: once publish ends with a pull request that is ready (not a draft), the
// job marks it as ready for people: a "[READY] " title prefix, the qa-auto:ready label, a comment
// and payload.pr_state. A job that continues an earlier job's pull request clears those first.

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const (
	// ReadyLabel is the label of a case-automation pull request that is ready.
	ReadyLabel = "qa-auto:ready"
	// AssistedLabel marks every pull request the job opens as written by an AI.
	AssistedLabel = "ai-assisted"
	// ReadyTitlePrefix starts the title of a ready pull request (repopool strips it at auto-merge).
	ReadyTitlePrefix = "[READY] "
	// PRStateDraft and PRStateReady are the values of payload.pr_state.
	PRStateDraft = "draft"
	PRStateReady = "ready"
)

var (
	// ErrEditAfterReady: ReadyPR marked the pull request ready but could not set its title and
	// body. finalPR still counts the pull request as ready.
	ErrEditAfterReady = errors.New("the pull request is ready but its title and body were not updated")
	// ErrPRNotSupported: the git host has no such pull request operation (a GitLab merge request).
	// The ready signals skip it without an event.
	ErrPRNotSupported = errors.New("not supported on this git host")
)

// PRLabeler is optional on RepoOps. Without it no label is added and a reused pull request is not
// turned back into a draft.
type PRLabeler interface {
	// LabelPR adds label to the pull request, creating it when the repository does not have it.
	LabelPR(ctx context.Context, ws Workspace, prURL, label string) error
	UnlabelPR(ctx context.Context, ws Workspace, prURL, label string) error
	// DraftPR turns the pull request back into a draft and sets its title.
	DraftPR(ctx context.Context, ws Workspace, prURL, title string) error
}

// readyTitle is the pull request title of a ready job: msg with the "[READY] " prefix, once.
func readyTitle(msg string) string {
	if strings.HasPrefix(msg, ReadyTitlePrefix) {
		return msg
	}
	return ReadyTitlePrefix + msg
}

// draftTitle is the title of the checkpoint draft pull request.
func (m *Machine) draftTitle(job Job) string {
	return Clip(m.Redact.Redact(fmt.Sprintf("test(%s): automate %s", job.Case.Code, firstLine(job.Case.Scenario))), 72)
}

// prWarn logs a best-effort pull request step that failed; an unsupported host is silent.
func (m *Machine) prWarn(ctx context.Context, job Job, what string, err error) {
	if errors.Is(err, ErrPRNotSupported) {
		return
	}
	m.ev(ctx, job, "warn", StepPR, what+" ("+Clip(m.Redact.Redact(err.Error()), 300)+")")
}

// readyComment is the comment of a ready pull request; result is the staging run line.
func readyComment(job Job, result string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "✅ Test case **%s** sudah dibuat dan pull request ini siap di-review / di-merge (ready).\n\n", job.Case.Code)
	if result != "" {
		fmt.Fprintf(&b, "%s\n", result)
	}
	if job.JobURL != "" {
		fmt.Fprintf(&b, "Job: %s\n", job.JobURL)
	}
	fmt.Fprintf(&b, "\nSaat squash-merge manual, hapus prefix `%s` dari judul commit.", strings.TrimSpace(ReadyTitlePrefix))
	return b.String()
}

// readySignals runs after finalPR reported a ready pull request and before pr_url is recorded:
// pr_state, then the labels, then the comment. Labels and comment are best effort.
func (m *Machine) readySignals(ctx context.Context, job Job, ws Workspace, url, result string) {
	m.readySignalsWith(ctx, job, ws, url, readyComment(job, result))
}

// readySignalsWith is readySignals with the ready comment given: Set Complete posts its own text
// (CASE_MANUAL_COMPLETE.md §5.3).
func (m *Machine) readySignalsWith(ctx context.Context, job Job, ws Workspace, url, comment string) {
	m.setPayload(ctx, job, "pr_state", PRStateReady)
	if l, ok := m.Repo.(PRLabeler); ok {
		if err := l.LabelPR(ctx, ws, url, ReadyLabel); err != nil {
			m.prWarn(ctx, job, "the "+ReadyLabel+" label could not be added", err)
		} else {
			m.ev(ctx, job, "info", StepPR, "label "+ReadyLabel+" added")
		}
	}
	m.labelAssisted(ctx, job, ws, url)
	if d, ok := m.Repo.(PRDrafter); ok {
		if err := d.CommentPR(ctx, ws, url, m.Redact.Redact(comment)); err != nil {
			m.prWarn(ctx, job, "the ready comment could not be added", err)
		}
	}
}

// labelAssisted adds the ai-assisted label (best effort; adding it twice changes nothing).
func (m *Machine) labelAssisted(ctx context.Context, job Job, ws Workspace, url string) {
	if l, ok := m.Repo.(PRLabeler); ok {
		if err := l.LabelPR(ctx, ws, url, AssistedLabel); err != nil {
			m.prWarn(ctx, job, "the "+AssistedLabel+" label could not be added", err)
		}
	}
}

// resetReusedPR clears the ready signal of an earlier job on the pull request this job continues
// (CASE_AUTO_PR.md §3.2), so a running or failed job never looks ready. Best effort.
func (m *Machine) resetReusedPR(ctx context.Context, job Job, ws Workspace, url string) {
	m.setPayload(ctx, job, "pr_state", PRStateDraft)
	l, ok := m.Repo.(PRLabeler)
	if !ok {
		return
	}
	if err := l.DraftPR(ctx, ws, url, m.draftTitle(job)); err != nil {
		m.prWarn(ctx, job, "the reused pull request could not be turned back into a draft", err)
	}
	if err := l.UnlabelPR(ctx, ws, url, ReadyLabel); err != nil {
		m.prWarn(ctx, job, "the "+ReadyLabel+" label could not be removed from the reused pull request", err)
	}
}
