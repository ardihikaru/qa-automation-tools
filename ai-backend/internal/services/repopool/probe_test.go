package repopool

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestProbeTokenRefusesOtherHost(t *testing.T) {
	if err := ProbeToken(context.Background(), "git.example.test", "fake", "https://github.com/o/r", time.Second); err == nil {
		t.Fatal("a repo on another host must be refused")
	}
	if err := ProbeToken(context.Background(), "github.com", "fake", "git@github.com:o/r.git", time.Second); err == nil {
		t.Fatal("an ssh URL cannot test a token")
	}
}

// A failing probe never returns git's output (which could echo a URL or credential prompt).
func TestProbeTokenErrorIsFixed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	SetGitHosts([]string{"127.0.0.1.nip.invalid"})
	t.Cleanup(func() { SetGitHosts(nil) })
	tok := strings.Repeat("z", 12)
	err := ProbeToken(context.Background(), "127.0.0.1.nip.invalid", tok, "https://127.0.0.1.nip.invalid/o/r.git", 5*time.Second)
	if err == nil {
		t.Fatal("unreachable host must fail")
	}
	if strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), "nip.invalid") {
		t.Fatalf("message leaks detail: %v", err)
	}
}
