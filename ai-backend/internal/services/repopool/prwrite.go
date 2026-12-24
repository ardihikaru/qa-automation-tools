package repopool

// Pull request writes through the REST API (`gh api`). `gh pr edit` reads the pull request's
// project cards over GraphQL first, and GitHub has ended that query, so every `gh pr edit` of the
// pinned gh fails and leaves the title, the body and the labels as they were (CASE_AUTO_PR.md
// §3.2). The REST endpoints do not touch projects.
//
// Every function here is WRITE-CLASS: the caller must have passed repoWriteAllowed(RepoOpOpenPR).

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ghWrite runs `gh api --method <method> <path> -f k=v ... --silent`. Values go as raw fields (-f):
// gh neither expands "@file" nor converts them, and there is no shell.
func (p *Pool) ghWrite(ctx context.Context, wt, method, path string, fields ...string) error {
	args := []string{"api", "--method", method, path, "--silent"}
	for _, f := range fields {
		args = append(args, "-f", f)
	}
	_, err := run(ctx, wt, []string{wt}, 60*time.Second, "gh", args...)
	return err
}

// editPR sets the title and, when body is not nil, the body of a pull request.
func (p *Pool) editPR(ctx context.Context, wt, prURL, title string, body *string) error {
	owner, repo, n, err := PRRepo(prURL)
	if err != nil {
		return err
	}
	fields := []string{"title=" + title}
	if body != nil {
		fields = append(fields, "body="+*body)
	}
	return p.ghWrite(ctx, wt, "PATCH", fmt.Sprintf("repos/%s/%s/pulls/%d", owner, repo, n), fields...)
}

func (p *Pool) addLabel(ctx context.Context, wt, prURL, label string) error {
	owner, repo, n, err := PRRepo(prURL)
	if err != nil {
		return err
	}
	return p.ghWrite(ctx, wt, "POST", fmt.Sprintf("repos/%s/%s/issues/%d/labels", owner, repo, n), "labels[]="+label)
}

// removeLabel removes a label; a label the pull request does not carry is not an error.
func (p *Pool) removeLabel(ctx context.Context, wt, prURL, label string) error {
	owner, repo, n, err := PRRepo(prURL)
	if err != nil {
		return err
	}
	err = p.ghWrite(ctx, wt, "DELETE", fmt.Sprintf("repos/%s/%s/issues/%d/labels/%s", owner, repo, n, url.PathEscape(label)))
	var re *runError
	if errors.As(err, &re) && strings.Contains(re.msg, "Label does not exist") {
		return nil
	}
	return err
}
