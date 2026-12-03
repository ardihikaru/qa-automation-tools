package repopool

// Self-hosted git hosts (MONOREPO_AND_GIT_HOSTS.md). GitHub is always allowed. An operator may add
// more hosts with QA_GIT_HOSTS (comma-separated hostnames); each one is authenticated with the
// token in QA_GIT_TOKEN__<SLUG>, which reaches git only through the child's environment and a
// credential helper that names the variable, never its value. Pull requests, auto-merge and PR
// status stay GitHub-only (they run `gh`): callers refuse them with ErrNotGitHub.

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

const (
	githubHost = "github.com"
	// EnvGitHosts names the operator allowlist of extra git hosts.
	EnvGitHosts = "QA_GIT_HOSTS"
	// tokenEnvPrefix + slug(host) names a host's token variable.
	tokenEnvPrefix = "QA_GIT_TOKEN__"
	maxHostSegs    = 8 // group/sub/.../repo
)

// ErrNotGitHub is returned for a GitHub-only operation (pull request, auto-merge, PR status) on a
// repository that lives on another git host.
var ErrNotGitHub = errors.New("this operation needs a GitHub repository")

var (
	hostNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	hostSegRe  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	slugCharRe = regexp.MustCompile(`[^A-Z0-9]`)

	gitHosts atomic.Pointer[[]string]
)

// ParseGitHosts parses a QA_GIT_HOSTS value: comma-separated hostnames, lower-cased and
// de-duplicated. github.com is implicit and dropped; entries that are not plain hostnames (a
// scheme, a port, a path, userinfo) are returned in invalid and ignored.
func ParseGitHosts(raw string) (hosts, invalid []string) {
	seen := map[string]bool{}
	for _, h := range strings.Split(raw, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		switch {
		case h == "" || h == githubHost || seen[h]:
			continue
		case len(h) > 253 || !hostNameRe.MatchString(h):
			invalid = append(invalid, h)
			continue
		}
		seen[h] = true
		hosts = append(hosts, h)
	}
	return hosts, invalid
}

// SetGitHosts replaces the allowlist of extra git hosts (call once at startup; tests restore it).
func SetGitHosts(hosts []string) {
	cp := append([]string(nil), hosts...)
	gitHosts.Store(&cp)
}

// GitHosts returns the allowlist of extra git hosts (empty = GitHub only).
func GitHosts() []string {
	if p := gitHosts.Load(); p != nil {
		return *p
	}
	return nil
}

func hostAllowed(h string) bool {
	h = strings.ToLower(h)
	for _, x := range GitHosts() {
		if x == h {
			return true
		}
	}
	return false
}

// TokenEnvName is the variable that holds the token for host: QA_GIT_TOKEN__ plus the host upper
// cased with every character that is not a letter or digit replaced by "_".
func TokenEnvName(host string) string {
	return tokenEnvPrefix + slugCharRe.ReplaceAllString(strings.ToUpper(host), "_")
}

// TokenValues returns the token values of the allowed hosts that are set (for log redaction).
func TokenValues() []string {
	var out []string
	for _, h := range GitHosts() {
		if v := os.Getenv(TokenEnvName(h)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// parseHostURL splits an https URL on an allowed non-GitHub host into host and path segments
// (".git" removed). ok is false for anything else.
func parseHostURL(raw string) (host string, segs []string, ok bool) {
	if len(raw) > 300 || !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "?#@ \t\r\n\\%") {
		return "", nil, false
	}
	rest := strings.TrimPrefix(raw, "https://")
	host, p, found := strings.Cut(rest, "/")
	if !found || !hostAllowed(host) {
		return "", nil, false
	}
	p = strings.TrimSuffix(p, ".git")
	segs = strings.Split(p, "/")
	if len(segs) < 2 || len(segs) > maxHostSegs {
		return "", nil, false
	}
	for _, s := range segs {
		if !hostSegRe.MatchString(s) || s == "." || s == ".." || strings.HasSuffix(s, ".git") {
			return "", nil, false
		}
	}
	return strings.ToLower(host), segs, true
}

// RepoHost returns "github.com" for a GitHub URL form, the host for a repo on an allowed git host,
// and "" for anything else.
func RepoHost(raw string) string {
	s := strings.TrimSpace(raw)
	if repoURLRe.MatchString(s) || strings.HasPrefix(s, "git@github.com:") || strings.HasPrefix(s, "ssh://git@github.com/") {
		return githubHost
	}
	if u, err := url.Parse(s); err == nil && strings.EqualFold(u.Host, githubHost) {
		return githubHost
	}
	if h, _, ok := parseHostURL(s); ok {
		return h
	}
	return ""
}

// IsGitHub reports whether raw is a GitHub repository URL.
func IsGitHub(raw string) bool { return RepoHost(raw) == githubHost }

// remoteOffGitHub reports whether a git remote names a host other than GitHub (an https/ssh URL
// or an scp-like "user@host:path"). A local path is not a host (tests use local bare origins).
func remoteOffGitHub(remote string) bool {
	s := strings.TrimSpace(remote)
	if IsGitHub(s) {
		return false
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return true
	}
	at, colon := strings.Index(s, "@"), strings.Index(s, ":")
	return at > 0 && colon > at && !strings.Contains(s[:at], "/")
}

// fetchURL is the https URL git clones and fetches from: the GitHub form for GitHub, else the
// validated host URL with its original case and a ".git" suffix. It never carries credentials.
func fetchURL(raw string) string {
	if h, segs, ok := parseHostURL(strings.TrimSpace(raw)); ok {
		return "https://" + h + "/" + strings.Join(segs, "/") + ".git"
	}
	return "https://github.com/" + NormalizeRepo(raw) + ".git"
}

// credentialHelper is the git credential helper for host: it answers "get" with the token read
// from the environment variable at run time, so the value is never in git's config, argv or logs.
func credentialHelper(host string) string {
	return fmt.Sprintf(`!f() { test "$1" = get || exit 0; echo username=oauth2; echo "password=${%s}"; }; f`, TokenEnvName(host))
}
