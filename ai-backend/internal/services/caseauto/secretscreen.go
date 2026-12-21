package caseauto

// The built-in deny list and secret pattern screen of the read protocol
// (CASE_AUTOMATION_AGENT.md §5.2). The manifest cannot change either of them.

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxReadFileBytes is the largest file the read protocol serves (§5.2).
const MaxReadFileBytes = 512 << 10

// RefusedSecret is the text served instead of a file the secret screen matched.
const RefusedSecret = "[refused: looks like it holds a secret]"

// deniedDirs are path segments that are never served, at any depth.
var deniedDirs = map[string]bool{
	".git": true, "node_modules": true, ".auth": true, ".runs": true, ".private": true, "_credentials": true,
}

// deniedNames are exact base names that are never served, at any depth.
var deniedNames = map[string]bool{
	".npmrc": true, ".mcp.json": true, "settings.local.json": true, "claude.local.md": true,
}

var deniedSuffixes = []string{".pem", ".key", ".crt", ".p12", ".pfx", ".jks"}

// deniedPrefixes are base-name prefixes that are never served, at any depth. `credentials*` is
// deliberately not listed: the case agent must see the credentials files and role names of the
// automation repo (decision 2026-12-21).
var deniedPrefixes = []string{"id_rsa", "id_ed25519"}

// secretPatterns are the §5.2 screen, exactly as specified.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`eyJ[\w-]{10,}\.[\w-]{10,}\.[\w-]{10,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`gh[pousr]_\w{30,}`),
	regexp.MustCompile(`github_pat_\w{30,}`),
	regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key)\s*[:=]\s*['"][^'"\s]{8,}['"]`),
}

// LooksSecret reports whether text matches the secret pattern screen. Such a file is refused,
// not redacted, and GREP hits in it are dropped.
func LooksSecret(text string) bool {
	for _, re := range secretPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// DeniedPath reports whether a repo-relative path (file or directory) is on the built-in deny
// list, and why. Every segment is checked, so a denied directory hides everything below it.
// Matching is case-insensitive. `.env*` and `env/**` are denied except files ending `.example`.
func DeniedPath(rel string) (string, bool) {
	rel = strings.Trim(path.Clean("/"+rel), "/")
	if rel == "" {
		return "", false
	}
	segs := strings.Split(rel, "/")
	lowerBase := strings.ToLower(segs[len(segs)-1])
	example := strings.HasSuffix(lowerBase, ".example")
	for i, seg := range segs {
		s := strings.ToLower(seg)
		last := i == len(segs)-1
		switch {
		case deniedDirs[s]:
			return seg + " is never served", true
		case deniedNames[s]:
			return seg + " is never served", true
		case strings.HasPrefix(s, ".env") && !example:
			return "env files are never served", true
		case s == "env" && !last && !example:
			return "env/ is never served", true
		case strings.Contains(s, "secret"):
			return "secret files are never served", true
		}
		for _, p := range deniedPrefixes {
			if strings.HasPrefix(s, p) {
				return seg + " is never served", true
			}
		}
		for _, suf := range deniedSuffixes {
			if strings.HasSuffix(s, suf) {
				return "key and certificate files are never served", true
			}
		}
	}
	return "", false
}

// servableText checks the content rules of §5.2: at most 512 KiB, valid UTF-8 without NUL, and
// not matching the secret screen. It returns the refusal text, or "" when the file may be served.
func servableText(b []byte) string {
	switch {
	case len(b) > MaxReadFileBytes:
		return "[refused: larger than 512 KiB]"
	case !utf8.Valid(b) || strings.IndexByte(string(b), 0) >= 0:
		return "[refused: not UTF-8 text]"
	case LooksSecret(string(b)):
		return RefusedSecret
	}
	return ""
}
