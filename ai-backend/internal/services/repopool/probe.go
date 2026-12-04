package repopool

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ProbeToken runs `git ls-remote --heads <repoURL>` with a candidate token for host
// (CONFIGURATION_AND_SECRETS.md 6.2). The token reaches git only through the child's environment
// (GH_TOKEN for github.com via gh, else QA_GIT_TOKEN__<SLUG> via the credential helper that names
// the variable). The process environment is not changed and git's output is never returned or
// logged: the answer is a fixed message.
func ProbeToken(ctx context.Context, host, token, repoURL string, timeout time.Duration) error {
	host = strings.ToLower(strings.TrimSpace(host))
	u, err := url.Parse(repoURL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), host) || u.User != nil {
		return errors.New("no https repository on this host to test against")
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GIT_TERMINAL_PROMPT=0",
		"GH_PROMPT_DISABLED=1",
		"GIT_CONFIG_COUNT=1",
	}
	if host == githubHost {
		env = append(env, "GH_TOKEN="+token,
			"GIT_CONFIG_KEY_0=credential.https://github.com.helper", "GIT_CONFIG_VALUE_0=!gh auth git-credential")
	} else {
		env = append(env, TokenEnvName(host)+"="+token,
			fmt.Sprintf("GIT_CONFIG_KEY_0=credential.https://%s.helper", host), "GIT_CONFIG_VALUE_0="+credentialHelper(host, TokenEnvName(host)))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--heads", "--", repoURL)
	cmd.Env = env
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return errors.New("git did not answer in time")
	}
	if err != nil {
		return errors.New("git could not read the repository with this token (wrong token, no access, or the host is unreachable)")
	}
	return nil
}
