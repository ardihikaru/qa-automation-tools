package configstore

// The registry lists every server setting the dashboard may edit (CONFIGURATION_AND_SECRETS.md
// section 5). Only listed keys are accepted. Validator messages name the rule, never the value.

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// ScopeServer is the scope of server settings.
const ScopeServer = "server"

// MaxValueLen bounds one stored value.
const MaxValueLen = 4096

// Group is one card of the Integrations & secrets tab.
type Group struct {
	ID    string
	Label string
}

// Groups in display order.
var Groups = []Group{
	{ID: "gaos", Label: "GAOS"},
	{ID: "git", Label: "Git hosts"},
	{ID: "ai", Label: "AI manager"},
	{ID: "executor", Label: "Playwright executor"},
	{ID: "objectstore", Label: "Object store"},
}

// Entry describes one editable key.
type Entry struct {
	Key         string
	Group       string
	Label       string
	Help        string
	Placeholder string
	Secret      bool
	AllowEmpty  bool
	Validate    func(string) error
	// HostToken is set on a generated QA_GIT_TOKEN__<SLUG> entry: the host it authenticates.
	HostToken string
}

// tokenPrefix + slug names a git host token (repopool.TokenEnvName).
const tokenPrefix = "QA_GIT_TOKEN__"

var tokenKeyRe = regexp.MustCompile(`^QA_GIT_TOKEN__[A-Z0-9_]{1,60}$`)

var fixed = []Entry{
	{Key: "GAOS_API_URL", Group: "gaos", Label: "GAOS API URL", Help: "Base URL of the GAOS REST API, e.g. https://gaos.example.com/api/v1.", Placeholder: "https://…/api/v1", Validate: gaosURL},
	{Key: "GAOS_API_TOKEN", Group: "gaos", Label: "GAOS API token", Help: "The QA bearer token the QA tools present to GAOS.", Placeholder: "gaos_…", Secret: true, Validate: gaosToken},
	{Key: "GAOS_WEB_URL", Group: "gaos", Label: "GAOS web URL", Help: "Public GAOS web app the product badges link to. Empty derives it from the API URL.", Placeholder: "https://…/app/", AllowEmpty: true, Validate: optional(httpURL)},
	{Key: "GAOS_INBOUND_TOKEN", Group: "gaos", Label: "GAOS inbound token", Help: "Bearer GAOS presents to /api/v1/gaos/*. Must differ from the API token.", Placeholder: "gaos_…", Secret: true, Validate: gaosToken},
	{Key: "RESULTS_INGEST_TOKEN", Group: "gaos", Label: "Results ingest token", Help: "Bearer CI presents to POST /api/v1/results/playwright.", Secret: true, Validate: minNoSpace(32)},
	{Key: "QA_SPEC_AUTO_MERGE", Group: "gaos", Label: "Spec auto-merge", Help: "on: a spec approved in the QA tools may be auto-merged when GAOS asks for it.", Placeholder: "off", Validate: oneOf("on", "off")},

	{Key: "GH_TOKEN", Group: "git", Label: "GitHub token", Help: "Used by gh and git for github.com (clone, pull requests, auto-merge).", Secret: true, Validate: minNoSpace(20)},
	{Key: "QA_GIT_HOSTS", Group: "git", Label: "Other git hosts", Help: "Self-hosted git hosts besides GitHub, comma-separated hostnames. Each gets its own token below.", Placeholder: "git.example.com", AllowEmpty: true, Validate: gitHosts},
	{Key: "REPO_POOL_ALLOWED_OWNERS", Group: "git", Label: "Allowed GitHub owners", Help: "Comma-separated GitHub owners whose repos may be added. Empty allows any.", AllowEmpty: true, Validate: owners},

	{Key: "AI_MANAGER_URL", Group: "ai", Label: "ai-manager URL (boot fallback)", Help: "Legacy boot fallback used only when no AI Profiles exist in the database. Manage active gateways in AI Profiles above.", Placeholder: "http://10.8.0.4:8099", Validate: httpURL},
	{Key: "AI_MANAGER_LOGIN_ID", Group: "ai", Label: "ai-manager login id (boot fallback)", Help: "Legacy boot fallback client id used only when no AI Profiles exist.", Validate: printable(1, 100)},
	{Key: "AI_MANAGER_SECRET_KEY", Group: "ai", Label: "ai-manager secret key (boot fallback)", Help: "Legacy boot fallback client secret used only when no AI Profiles exist.", Secret: true, Validate: minLen(8)},
	{Key: "AI_MANAGER_MODEL", Group: "ai", Label: "Model (boot fallback)", Help: "Legacy boot fallback model used only when no AI Profiles exist.", AllowEmpty: true, Validate: model},
	{Key: "AI_TRANSLATION_MODEL", Group: "ai", Label: "Translation model / tier", Help: "Use \"standard\" (default) or \"heavy\" to follow the active AI Profile's tier pair, an explicit model name to pin, or leave empty to turn translation off.", AllowEmpty: true, Validate: model},

	{Key: "PLAYWRIGHT_EXECUTOR_URL", Group: "executor", Label: "Executor URL", Help: "playwright-executor base URL. Empty makes case runs fail.", Placeholder: "http://10.8.0.9:8141", Validate: httpURL},
	{Key: "PLAYWRIGHT_EXECUTOR_TOKEN", Group: "executor", Label: "Executor token", Help: "Bearer this instance presents to playwright-executor.", Secret: true, Validate: minNoSpace(16)},

	{Key: "MINIO_ENDPOINT", Group: "objectstore", Label: "Endpoint", Help: "host:port of the S3-compatible store, without a scheme.", Placeholder: "s3.example.com:443", Validate: hostPort},
	{Key: "MINIO_ACCESS_KEY", Group: "objectstore", Label: "Access key", Secret: true, Validate: minLen(3)},
	{Key: "MINIO_SECRET_KEY", Group: "objectstore", Label: "Secret key", Secret: true, Validate: minLen(8)},
	{Key: "MINIO_BUCKET", Group: "objectstore", Label: "Bucket", Help: "The permanent bucket for cached exports.", Validate: bucket},
}

// Fixed returns the fixed registry entries (no generated host tokens).
func Fixed() []Entry { return append([]Entry(nil), fixed...) }

// HostTokenEntry is the generated entry of a git host's token.
func HostTokenEntry(host string) Entry {
	return Entry{Key: repopool.TokenEnvName(host), Group: "git", Label: "Token for " + host,
		Help:   "Used only for https git operations on " + host + ". Empty = anonymous (public repos only).",
		Secret: true, Validate: minNoSpace(8), HostToken: host}
}

// Entries returns the registry for a configured QA_GIT_HOSTS value: the fixed keys plus one
// token key per host, placed after QA_GIT_HOSTS.
func Entries(gitHostsValue string) []Entry {
	hosts, _ := repopool.ParseGitHosts(gitHostsValue)
	out := make([]Entry, 0, len(fixed)+len(hosts))
	for _, e := range fixed {
		out = append(out, e)
		if e.Key == "QA_GIT_HOSTS" {
			for _, h := range hosts {
				out = append(out, HostTokenEntry(h))
			}
		}
	}
	return out
}

// Lookup finds the entry of key for the given configured QA_GIT_HOSTS value.
func Lookup(key, gitHostsValue string) (Entry, bool) {
	for _, e := range Entries(gitHostsValue) {
		if e.Key == key {
			return e, true
		}
	}
	return Entry{}, false
}

// Applicable reports whether a stored server key may be applied at boot: a fixed key or any git
// host token name (a token of a host no longer listed is harmless, repopool only reads listed hosts).
func Applicable(key string) bool {
	for _, e := range fixed {
		if e.Key == key {
			return true
		}
	}
	return tokenKeyRe.MatchString(key)
}

// IsHostTokenKey reports whether key is a git host token name.
func IsHostTokenKey(key string) bool { return tokenKeyRe.MatchString(key) }

// Check normalises and validates a candidate value for an entry.
func (e Entry) Check(v string) (string, error) {
	v = strings.TrimSpace(v)
	if len(v) > MaxValueLen {
		return "", fmt.Errorf("at most %d bytes", MaxValueLen)
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", errors.New("must not contain control characters or line breaks")
		}
	}
	if v == "" {
		if e.AllowEmpty {
			return "", nil
		}
		return "", errors.New("is required (use Clear to go back to the deploy env value)")
	}
	if e.Validate != nil {
		if err := e.Validate(v); err != nil {
			return "", err
		}
	}
	return v, nil
}

// ---- validators ----

func optional(f func(string) error) func(string) error {
	return func(v string) error {
		if v == "" {
			return nil
		}
		return f(v)
	}
}

func httpURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return errors.New("must be an http(s) URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("must not carry userinfo, a query or a fragment")
	}
	return nil
}

func gaosURL(v string) error {
	if err := httpURL(v); err != nil {
		return err
	}
	u, _ := url.Parse(v)
	if u.Scheme == "http" {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || !(ip.IsLoopback() || ip.IsPrivate()) {
			return errors.New("must be https (http only to a loopback or private IP address)")
		}
	}
	return nil
}

func gaosToken(v string) error {
	if !strings.HasPrefix(v, "gaos_") || len(v) < 37 || strings.ContainsAny(v, " \t") {
		return errors.New("must start with gaos_ and have at least 37 characters")
	}
	return nil
}

func minLen(n int) func(string) error {
	return func(v string) error {
		if len(v) < n {
			return fmt.Errorf("must have at least %d characters", n)
		}
		return nil
	}
}

func minNoSpace(n int) func(string) error {
	return func(v string) error {
		if len(v) < n || strings.ContainsAny(v, " \t") {
			return fmt.Errorf("must have at least %d characters and no spaces", n)
		}
		return nil
	}
}

func oneOf(opts ...string) func(string) error {
	return func(v string) error {
		for _, o := range opts {
			if v == o {
				return nil
			}
		}
		return fmt.Errorf("must be one of: %s", strings.Join(opts, ", "))
	}
}

func printable(lo, hi int) func(string) error {
	return func(v string) error {
		if len(v) < lo || len(v) > hi {
			return fmt.Errorf("must have %d to %d characters", lo, hi)
		}
		return nil
	}
}

var modelRe = regexp.MustCompile(`^[A-Za-z0-9._:/-]{0,100}$`)

func model(v string) error {
	if !modelRe.MatchString(v) {
		return errors.New("must be a model name (letters, digits and . _ : / -, at most 100)")
	}
	return nil
}

func gitHosts(v string) error {
	if _, bad := repopool.ParseGitHosts(v); len(bad) > 0 {
		return fmt.Errorf("must be comma-separated plain hostnames (%d entries are not)", len(bad))
	}
	return nil
}

var ownerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

func owners(v string) error {
	for _, o := range strings.Split(v, ",") {
		if o = strings.TrimSpace(o); o != "" && !ownerRe.MatchString(o) {
			return errors.New("must be comma-separated GitHub owner names")
		}
	}
	return nil
}

func hostPort(v string) error {
	if strings.Contains(v, "://") || strings.ContainsAny(v, "/ ") {
		return errors.New("must be host:port without a scheme or path")
	}
	h, p, err := net.SplitHostPort(v)
	if err != nil || h == "" || p == "" {
		return errors.New("must be host:port")
	}
	return nil
}

var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func bucket(v string) error {
	if !bucketRe.MatchString(v) {
		return errors.New("must be a bucket name (3-63 lower-case letters, digits, dots, hyphens)")
	}
	return nil
}
