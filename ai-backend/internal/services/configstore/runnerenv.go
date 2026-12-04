package configstore

// Per-product runner env (CONFIGURATION_AND_SECRETS.md section 7): one sealed JSON document per
// product under scope product:<id>, key runner_env. The executor applies the same limits
// (playwright-executor/src/runEnv.ts).

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// RunnerEnvKey is the k of a product's runner env row.
const RunnerEnvKey = "runner_env"

// Runner env limits, mirrored by the executor.
const (
	MaxRunnerVars       = 100
	MaxRunnerValueBytes = 4 * 1024
	MaxRunnerTotalBytes = 32 * 1024
	// MaxRunnerEncodedBytes bounds the JSON encoding of the env map, so the executor's 64 KiB body
	// limit always holds (json.Marshal escapes <, > and & to six bytes each).
	MaxRunnerEncodedBytes = 48 * 1024
)

var (
	envNameRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
	sensitiveRe = regexp.MustCompile(`(?i)(PASSWORD|PASSWD|PASS|PWD|TOKEN|SECRET|KEY|CREDENTIAL|PRIVATE|AUTH)`)
)

// reservedRunnerNames are set by the executor itself or would change how node runs.
var reservedRunnerNames = map[string]bool{
	"PATH": true, "HOME": true, "NODE_OPTIONS": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true,
	"PLAYWRIGHT_JSON_OUTPUT_NAME": true, "VENDOR_E2E_RUN": true, "TEST_ENV": true, "QA_NAV_OUTPUT": true,
}

// RunnerVar is one variable of a runner env.
type RunnerVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

// RunnerEnv is the sealed document.
type RunnerEnv struct {
	Vars []RunnerVar `json:"vars"`
}

// LooksSecret reports whether a variable name suggests a secret value.
func LooksSecret(name string) bool { return sensitiveRe.MatchString(name) }

// CheckRunnerName validates one variable name.
func CheckRunnerName(name string) error {
	if !envNameRe.MatchString(name) || strings.HasPrefix(name, "__") {
		return fmt.Errorf("%q is not a valid variable name (letters, digits and _, not starting with a digit, at most 100)", clip(name, 40))
	}
	if reservedRunnerNames[strings.ToUpper(name)] || strings.HasPrefix(strings.ToUpper(name), "BRAIN_TOWN_") {
		return fmt.Errorf("%s is reserved by the executor", name)
	}
	return nil
}

// Validate checks names, sizes and duplicates. Messages name variables, never values.
func (e RunnerEnv) Validate() error {
	if len(e.Vars) > MaxRunnerVars {
		return fmt.Errorf("at most %d variables", MaxRunnerVars)
	}
	seen := map[string]bool{}
	total := 0
	for _, v := range e.Vars {
		if err := CheckRunnerName(v.Name); err != nil {
			return err
		}
		if seen[v.Name] {
			return fmt.Errorf("%s is listed twice", v.Name)
		}
		seen[v.Name] = true
		if len(v.Value) > MaxRunnerValueBytes {
			return fmt.Errorf("the value of %s is longer than %d bytes", v.Name, MaxRunnerValueBytes)
		}
		for _, r := range v.Value {
			// A line break is allowed (a PEM key); other control characters are not: the executor's
			// redaction turns them into spaces before matching, so such a value would not be masked.
			if r != '\n' && (r < 0x20 || r == 0x7f) {
				return fmt.Errorf("the value of %s contains a control character", v.Name)
			}
		}
		total += len(v.Value)
	}
	if total > MaxRunnerTotalBytes {
		return fmt.Errorf("all values together exceed %d bytes", MaxRunnerTotalBytes)
	}
	if b, err := json.Marshal(e.Map()); err != nil || len(b) > MaxRunnerEncodedBytes {
		return fmt.Errorf("the variables are too large to send to the executor (at most %d bytes encoded)", MaxRunnerEncodedBytes)
	}
	return nil
}

// Map returns name → value for the executor.
func (e RunnerEnv) Map() map[string]string {
	out := make(map[string]string, len(e.Vars))
	for _, v := range e.Vars {
		out[v.Name] = v.Value
	}
	return out
}

// Marshal is the plaintext that gets sealed.
func (e RunnerEnv) Marshal() (string, error) {
	if e.Vars == nil {
		e.Vars = []RunnerVar{}
	}
	b, err := json.Marshal(e)
	return string(b), err
}

// ParseRunnerEnv reads a sealed document's plaintext.
func ParseRunnerEnv(s string) (RunnerEnv, error) {
	var e RunnerEnv
	if err := json.Unmarshal([]byte(s), &e); err != nil {
		return RunnerEnv{}, fmt.Errorf("the stored runner env is not readable")
	}
	return e, nil
}

// ImportResult is ParseDotenv's answer: the variables in file order and the 1-based numbers of
// lines that were not KEY=value (never their text).
type ImportResult struct {
	Vars     []RunnerVar
	BadLines []int
}

var inlineCommentRe = regexp.MustCompile(`\s+#.*$`)

var dotenvLineRe = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

// ParseDotenv parses KEY=value text with the executor's dotenv rules (export, quotes, # comments,
// a quoted value may span lines, "\n" expands inside double quotes). A later duplicate wins.
// Sensitive-looking names are marked secret.
func ParseDotenv(text string) ImportResult {
	var res ImportResult
	idx := map[string]int{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := dotenvLineRe.FindStringSubmatch(line)
		if m == nil {
			res.BadLines = append(res.BadLines, i+1)
			continue
		}
		v := m[2]
		if v != "" && (v[0] == '"' || v[0] == '\'') {
			q := v[0]
			for strings.LastIndexByte(v, q) == 0 && i+1 < len(lines) {
				i++
				v += "\n" + lines[i]
			}
			if end := strings.LastIndexByte(v, q); end > 0 {
				v = v[1:end]
				if q == '"' {
					v = strings.ReplaceAll(v, `\n`, "\n")
				}
			}
		} else {
			v = strings.TrimSpace(inlineCommentRe.ReplaceAllString(v, ""))
		}
		rv := RunnerVar{Name: m[1], Value: v, Secret: LooksSecret(m[1])}
		if j, ok := idx[rv.Name]; ok {
			res.Vars[j] = rv
			continue
		}
		idx[rv.Name] = len(res.Vars)
		res.Vars = append(res.Vars, rv)
	}
	return res
}

// Merge returns base with every variable of add set (replacing one of the same name, keeping
// order). A variable that was secret stays secret: an import never turns a stored secret into a
// value the API would return.
func Merge(base, add []RunnerVar) []RunnerVar {
	out := append([]RunnerVar(nil), base...)
	idx := map[string]int{}
	for i, v := range out {
		idx[v.Name] = i
	}
	for _, v := range add {
		if j, ok := idx[v.Name]; ok {
			v.Secret = v.Secret || out[j].Secret
			out[j] = v
			continue
		}
		idx[v.Name] = len(out)
		out = append(out, v)
	}
	return out
}
