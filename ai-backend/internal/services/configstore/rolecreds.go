package configstore

// Per-product role login accounts of the automation repo (ROLE_LOGIN_CREDENTIALS.md): one sealed
// JSON document per product under scope product:<id>, key role_credentials. Each role is delivered
// to case_run as QA_ROLE_<ROLE>_USERNAME / QA_ROLE_<ROLE>_PASSWORD on top of the runner env.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// RoleCredentialsKey is the k of a product's role credentials row.
const RoleCredentialsKey = "role_credentials"

// RoleEnvPrefix starts every variable that carries a role account. The runner env write path
// refuses names with this prefix (case-sensitive).
const RoleEnvPrefix = "QA_ROLE_"

// Role credential limits (ROLE_LOGIN_CREDENTIALS.md decisions 3 and 10).
const (
	MaxRoles            = 30
	MaxRoleNameLen      = 30
	MaxRoleUsernameLen  = 100
	MinRolePasswordLen  = 8
	MaxRolePasswordSize = 4096
	// RolePlaceholder is the automation repo's "not filled in" template value.
	RolePlaceholder = "__FROM_PASSWORD_MANAGER__"
)

var roleNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// RoleCredential is one role account.
type RoleCredential struct {
	Role     string `json:"role"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// RoleCredentials is the sealed document.
type RoleCredentials struct {
	Roles []RoleCredential `json:"roles"`
}

// RoleEnvNames returns the two variable names of a role.
func RoleEnvNames(role string) (username, password string) {
	base := RoleEnvPrefix + strings.ToUpper(strings.ReplaceAll(role, "-", "_"))
	return base + "_USERNAME", base + "_PASSWORD"
}

// CheckRoleName validates a role name.
func CheckRoleName(role string) error {
	if len(role) == 0 || len(role) > MaxRoleNameLen || !roleNameRe.MatchString(role) {
		return fmt.Errorf("role must be lower-case letters and digits, words joined by '-', at most %d characters", MaxRoleNameLen)
	}
	return nil
}

func checkRoleValue(field, role, v string) error {
	if v != strings.TrimSpace(v) {
		return fmt.Errorf("the %s of role %s has leading or trailing spaces", field, role)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("the %s of role %s contains a control character", field, role)
		}
	}
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return fmt.Errorf("the %s of role %s looks like a URL", field, role)
	}
	if v == RolePlaceholder {
		return fmt.Errorf("the %s of role %s is the template placeholder", field, role)
	}
	return nil
}

// CheckRoleCredential validates one account. Messages name the role and field, never a value.
func CheckRoleCredential(c RoleCredential) error {
	if err := CheckRoleName(c.Role); err != nil {
		return err
	}
	if c.Username == "" || utf8.RuneCountInString(c.Username) > MaxRoleUsernameLen {
		return fmt.Errorf("the username of role %s must be 1 to %d characters", c.Role, MaxRoleUsernameLen)
	}
	if err := checkRoleValue("username", c.Role, c.Username); err != nil {
		return err
	}
	if utf8.RuneCountInString(c.Password) < MinRolePasswordLen || len(c.Password) > MaxRolePasswordSize {
		return fmt.Errorf("the password of role %s must be at least %d characters and at most %d bytes", c.Role, MinRolePasswordLen, MaxRolePasswordSize)
	}
	return checkRoleValue("password", c.Role, c.Password)
}

// Validate checks every account, the role count and duplicates.
func (rc RoleCredentials) Validate() error {
	if len(rc.Roles) > MaxRoles {
		return fmt.Errorf("at most %d roles", MaxRoles)
	}
	seen := map[string]bool{}
	for _, c := range rc.Roles {
		if err := CheckRoleCredential(c); err != nil {
			return err
		}
		if seen[c.Role] {
			return fmt.Errorf("role %s is listed twice", c.Role)
		}
		seen[c.Role] = true
	}
	return nil
}

// Find returns the index of a role, or -1.
func (rc RoleCredentials) Find(role string) int {
	for i, c := range rc.Roles {
		if c.Role == role {
			return i
		}
	}
	return -1
}

// Vars returns the role variables in role order (username, then password).
func (rc RoleCredentials) Vars() []RunnerVar {
	out := make([]RunnerVar, 0, 2*len(rc.Roles))
	for _, c := range rc.Roles {
		u, p := RoleEnvNames(c.Role)
		out = append(out, RunnerVar{Name: u, Value: c.Username}, RunnerVar{Name: p, Value: c.Password, Secret: true})
	}
	return out
}

// Combine returns the runner env with the role variables set on top (a role variable wins on a
// name clash), ready for RunnerEnv.Validate and Map.
func (rc RoleCredentials) Combine(base RunnerEnv) RunnerEnv {
	return RunnerEnv{Vars: Merge(base.Vars, rc.Vars())}
}

// Marshal is the plaintext that gets sealed.
func (rc RoleCredentials) Marshal() (string, error) {
	if rc.Roles == nil {
		rc.Roles = []RoleCredential{}
	}
	b, err := json.Marshal(rc)
	return string(b), err
}

// ParseRoleCredentials reads a sealed document's plaintext.
func ParseRoleCredentials(s string) (RoleCredentials, error) {
	var rc RoleCredentials
	if err := json.Unmarshal([]byte(s), &rc); err != nil {
		return RoleCredentials{}, fmt.Errorf("the stored role credentials are not readable")
	}
	return rc, nil
}

// RoleClashes lists runner env names that start with RoleEnvPrefix (saved before the prefix was
// reserved). Names only.
func RoleClashes(env RunnerEnv) []string {
	out := []string{}
	for _, v := range env.Vars {
		if strings.HasPrefix(v.Name, RoleEnvPrefix) {
			out = append(out, v.Name)
		}
	}
	return out
}
