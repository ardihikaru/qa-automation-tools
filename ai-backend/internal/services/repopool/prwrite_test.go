package repopool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testPR = "https://github.com/o/r/pull/12"

// ghScript puts a `gh` on PATH that writes each argument on its own line to <dir>/args and then
// runs body.
func ghScript(t *testing.T, body string) (args func() string) {
	t.Helper()
	dir := t.TempDir()
	f := filepath.Join(dir, "args")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >> \"" + f + "\"\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(f); _ = os.Remove(f); return string(b) }
}

func TestPRWritesUseREST(t *testing.T) {
	p, _ := automationPool(t)
	ctx, wt := context.Background(), t.TempDir()
	args := ghScript(t, "exit 0")
	body := "@/etc/passwd $(id) `id`\n\"quoted\"\n=x"
	if err := p.editPR(ctx, wt, testPR, "a title", &body); err != nil {
		t.Fatal(err)
	}
	got := args()
	if !strings.HasPrefix(got, "api\n--method\nPATCH\nrepos/o/r/pulls/12\n--silent\n") || !strings.Contains(got, "-f\ntitle=a title\n-f\nbody="+body+"\n") {
		t.Errorf("edit: %q", got)
	}
	if err := p.editPR(ctx, wt, testPR, "t", nil); err != nil || strings.Contains(args(), "body=") {
		t.Errorf("a title-only edit sent a body (%v)", err)
	}
	if err := p.addLabel(ctx, wt, testPR, "qa-auto:ready"); err != nil {
		t.Fatal(err)
	}
	if got := args(); !strings.Contains(got, "POST\nrepos/o/r/issues/12/labels\n") || !strings.Contains(got, "-f\nlabels[]=qa-auto:ready\n") {
		t.Errorf("label: %q", got)
	}
	if err := p.removeLabel(ctx, wt, testPR, "a b/c"); err != nil {
		t.Fatal(err)
	}
	if got := args(); !strings.Contains(got, "DELETE\nrepos/o/r/issues/12/labels/a%20b%2Fc\n") {
		t.Errorf("unlabel: %q", got)
	}
	if err := p.editPR(ctx, wt, "https://evil.example/o/r/pull/1", "t", nil); err == nil || args() != "" {
		t.Error("a foreign URL was used")
	}
}

func TestRemoveLabelThatIsNotThere(t *testing.T) {
	p, _ := automationPool(t)
	ghScript(t, "echo 'gh: Label does not exist (HTTP 404)' >&2; exit 1")
	if err := p.removeLabel(context.Background(), t.TempDir(), testPR, "x"); err != nil {
		t.Errorf("a missing label is an error: %v", err)
	}
	ghScript(t, "echo 'gh: Not Found (HTTP 404)' >&2; exit 1")
	if err := p.removeLabel(context.Background(), t.TempDir(), testPR, "x"); err == nil {
		t.Error("another 404 was hidden")
	}
}

// ReadyPR marks ready first; a failed edit is ErrEditAfterReady.
func TestReadyPREditsOverREST(t *testing.T) {
	p, root := automationPool(t)
	wt, err := p.AddWorktree(context.Background(), "auto", "qa-auto/tc-a-001", "main")
	if err != nil {
		t.Fatal(err)
	}
	wtGit(t, filepath.Join(root, "auto"), "remote", "set-url", "origin", "https://github.com/o/r.git")
	args := ghScript(t, "exit 0")
	if err := p.ReadyPR(context.Background(), wt, testPR, "t", "b"); err != nil {
		t.Fatal(err)
	}
	if got := args(); strings.Index(got, "pr\nready") > strings.Index(got, "PATCH") || strings.Contains(got, "pr\nedit") {
		t.Errorf("%q", got)
	}
	ghScript(t, `[ "$1" = api ] && exit 1; exit 0`)
	if err := p.ReadyPR(context.Background(), wt, testPR, "t", "b"); !errors.Is(err, ErrEditAfterReady) {
		t.Errorf("%v", err)
	}
}

func TestRepoSlug(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/Acme/Repo.git": "Acme/Repo", "https://github.com/acme/repo": "acme/repo", "https://github.com/acme/repo/": "acme/repo",
		"git@github.com:acme/repo.git": "acme/repo", "ssh://git@github.com/acme/repo.git": "acme/repo",
		"https://evil.example/acme/repo": "", "": "", "https://github.com/acme": "",
	} {
		if got := RepoSlug(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
