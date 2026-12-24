package repopool

// Self-hosted git hosts (MONOREPO_AND_GIT_HOSTS.md). GitHub is always allowed. An operator may add
// more hosts with QA_GIT_HOSTS (comma-separated hostnames); each one is authenticated with the
// token in QA_GIT_TOKEN__<SLUG>, which reaches git only through the child's environment and a
// credential helper that names the variable, never its value. Pull requests, auto-merge and PR
// status stay GitHub-only (they run `gh`): callers refuse them with ErrNotGitHub. Spec merge
// requests on an allowed GitLab host are the one exception (docs/designs/GITLAB_MERGE_REQUESTS.md):
// Push and OpenPR use the host's write token QA_GIT_WRITE_TOKEN__<SLUG> (gitlab.go).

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
	// writeTokenEnvPrefix + slug(host) names a host's write token (GITLAB_MERGE_REQUESTS.md G3).
	writeTokenEnvPrefix = "QA_GIT_WRITE_TOKEN__"
	maxHostSegs         = 8 // group/sub/.../repo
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

// WriteTokenEnvName is the variable that holds the write token for host: QA_GIT_WRITE_TOKEN__ plus
// the same slug as TokenEnvName (GITLAB_MERGE_REQUESTS.md §3.1).
func WriteTokenEnvName(host string) string {
	return writeTokenEnvPrefix + slugCharRe.ReplaceAllString(strings.ToUpper(host), "_")
}

// TokenValues returns the read and write token values of the allowed hosts that are set (for log
// redaction and the AI-conversation screen).
func TokenValues() []string {
	var out []string
	for _, h := range GitHosts() {
		for _, name := range []string{TokenEnvName(h), WriteTokenEnvName(h)} {
			if v := os.Getenv(name); v != "" {
				out = append(out, v)
			}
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

// RepoSlug is the "owner/name" of a repo URL ("group/sub/name" on another allowed git host), without
// a ".git" suffix; "" when raw is not a URL this pool accepts.
func RepoSlug(raw string) string {
	s := strings.TrimSpace(raw)
	switch RepoHost(s) {
	case "":
		return ""
	case githubHost:
		if rest, ok := strings.CutPrefix(s, "git@github.com:"); ok {
			s = rest
		} else if u, err := url.Parse(s); err == nil {
			s = u.Path
		} else {
			return ""
		}
		s = strings.TrimSuffix(strings.Trim(s, "/"), ".git")
		if strings.Count(s, "/") != 1 {
			return ""
		}
		return s
	}
	_, segs, _ := parseHostURL(s)
	return strings.Join(segs, "/")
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

// credentialHelper is a git credential helper: it answers "get" with the token read from the
// environment variable varName at run time, so the value is never in git's config, argv or logs.
// The read path names TokenEnvName(host); the write-token push names WriteTokenEnvName(host).
func credentialHelper(host, varName string) string {
	_ = host
	return fmt.Sprintf(`!f() { test "$1" = get || exit 0; echo username=oauth2; echo "password=${%s}"; }; f`, varName)
}

// Errors of the GitLab merge-request path (GITLAB_MERGE_REQUESTS.md §5.1). Exported so internal/api
// can test them with errors.Is; the user-facing text is HostError.Error().
var (
	ErrNoWriteToken       = errors.New("automation merge requests on this host need its write token")
	ErrWriteTokenRejected = errors.New("the git host refused the write token for this repository")
	ErrGitHostRedirected  = errors.New("the git host redirected the API")
	ErrGitHostUnreachable = errors.New("the git host could not be reached")
	ErrBranchExists       = errors.New("the branch already exists on the git host")
	ErrMROpenConflict     = errors.New("an open merge request from this branch is not the tool's")
	ErrMRRefused          = errors.New("the git host refused the merge request")
)

// HostError carries the host, the branch and the status of a GitLab-path error; Error() is the
// message a person reads (the job's fail line and the API message), Unwrap the sentinel.
type HostError struct {
	Kind      error  // one of the sentinels above, ErrOriginUnsafe or ErrNoOrigin
	Host      string // the git host
	Branch    string // qa-auto/<code>, when known
	Status    int    // the HTTP status for ErrMRRefused, else 0
	AfterPost bool   // ErrGitHostUnreachable after a POST that may have created the merge request
}

func (e *HostError) Unwrap() error { return e.Kind }

func (e *HostError) Error() string {
	h := e.Host
	if h == "" {
		h = "the git host"
	}
	br := e.Branch
	if br == "" {
		br = "the qa-auto branch"
	}
	switch e.Kind {
	case ErrNoWriteToken:
		return fmt.Sprintf("Automation merge requests on %s need the write token %s (a GitLab Developer token with api and write_repository). If %s is not a GitLab server, this tool cannot open merge requests there.", h, WriteTokenEnvName(e.Host), h)
	case ErrWriteTokenRejected:
		return fmt.Sprintf("The write token for %s cannot open merge requests on this repository (expired, revoked, missing scope, wrong project, role below Developer, merge requests or repository disabled, project archived, or qa-auto/* protected).", h)
	case ErrGitHostRedirected:
		return fmt.Sprintf("%s redirected its API; a relative URL root or a proxy in front of GitLab is not supported.", h)
	case ErrGitHostUnreachable:
		msg := fmt.Sprintf("%s could not be reached; try again later.", h)
		if e.Branch != "" {
			msg += " The branch " + e.Branch + " may be left in place."
		}
		if e.AfterPost {
			msg += fmt.Sprintf(" A merge request may have been created; check %s on %s before running the action again.", br, h)
		}
		return msg
	case ErrBranchExists:
		return fmt.Sprintf("%s already exists on %s. Delete that branch (and close its merge request, if any), then run the action again.", br, h)
	case ErrMROpenConflict:
		return fmt.Sprintf("An open merge request from %s on %s does not match this push; the branch is left in place. Close that merge request and delete the branch, then run the action again.", br, h)
	case ErrMRRefused:
		return fmt.Sprintf("%s refused the merge request (%d); the branch %s is left in place.", h, e.Status, br)
	case ErrOriginUnsafe:
		return "The automation repo's git config is not safe for a write-token push (a key outside the allow-list, a second origin or url, or an origin that does not match the product repo). Fix the clone's .git/config or re-clone it."
	case ErrNoOrigin:
		return "The automation worktree has no origin remote."
	}
	return e.Kind.Error()
}

// wrapHost wraps a GitLab-path sentinel in a HostError (other errors are returned unchanged). An
// existing HostError keeps its kind and gains the branch when it had none.
func wrapHost(err error, host, branch string, status int) error {
	if err == nil {
		return nil
	}
	var he *HostError
	if errors.As(err, &he) {
		cp := *he
		if cp.Branch == "" {
			cp.Branch = branch
		}
		if cp.Host == "" {
			cp.Host = host
		}
		return &cp
	}
	for _, k := range []error{ErrNoWriteToken, ErrWriteTokenRejected, ErrGitHostRedirected, ErrGitHostUnreachable,
		ErrBranchExists, ErrMROpenConflict, ErrMRRefused, ErrOriginUnsafe, ErrNoOrigin} {
		if errors.Is(err, k) {
			return &HostError{Kind: k, Host: host, Branch: branch, Status: status}
		}
	}
	return err
}
