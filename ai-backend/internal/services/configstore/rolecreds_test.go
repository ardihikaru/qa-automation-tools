package configstore

import (
	"strings"
	"testing"
)

var fakeRolePass = "fake" + strings.Repeat("R", 10)

func TestRoleEnvNamesAndName(t *testing.T) {
	u, p := RoleEnvNames("ward-nurse")
	if u != "QA_ROLE_WARD_NURSE_USERNAME" || p != "QA_ROLE_WARD_NURSE_PASSWORD" {
		t.Fatalf("%s %s", u, p)
	}
	for _, ok := range []string{"lab", "ward-doctor", "a1-b2-c3"} {
		if CheckRoleName(ok) != nil {
			t.Fatalf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "Lab", "ward_nurse", "-lab", "lab-", "a--b", strings.Repeat("a", 31)} {
		if CheckRoleName(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestRoleCredentialValidation(t *testing.T) {
	good := RoleCredential{Role: "lab", Username: "AUTO-lab", Password: fakeRolePass}
	if err := CheckRoleCredential(good); err != nil {
		t.Fatal(err)
	}
	cases := map[string]RoleCredential{
		"short password":  {Role: "lab", Username: "u", Password: "1234567"},
		"multibyte short": {Role: "lab", Username: "u", Password: "ééé"},
		"space":           {Role: "lab", Username: " u", Password: fakeRolePass},
		"control":         {Role: "lab", Username: "u", Password: fakeRolePass + "\n"},
		"url":             {Role: "lab", Username: "https://x", Password: fakeRolePass},
		"placeholder":     {Role: "lab", Username: "u", Password: RolePlaceholder},
		"empty username":  {Role: "lab", Username: "", Password: fakeRolePass},
		"bad role":        {Role: "Lab", Username: "u", Password: fakeRolePass},
	}
	for name, c := range cases {
		err := CheckRoleCredential(c)
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		if strings.Contains(err.Error(), fakeRolePass) {
			t.Fatalf("%s: value in error", name)
		}
	}
	dup := RoleCredentials{Roles: []RoleCredential{good, good}}
	if dup.Validate() == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestRoleCombineAndRoundTrip(t *testing.T) {
	rc := RoleCredentials{Roles: []RoleCredential{{Role: "lab", Username: "AUTO-lab", Password: fakeRolePass}}}
	base := RunnerEnv{Vars: []RunnerVar{{Name: "BASE_URL", Value: "https://s.example.test"}, {Name: "QA_ROLE_LAB_USERNAME", Value: "old"}}}
	c := rc.Combine(base)
	m := c.Map()
	if m["QA_ROLE_LAB_USERNAME"] != "AUTO-lab" || m["QA_ROLE_LAB_PASSWORD"] != fakeRolePass || m["BASE_URL"] == "" {
		t.Fatalf("combine %v", len(m))
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("combined map must pass Validate: %v", err)
	}
	if got := RoleClashes(base); len(got) != 1 || got[0] != "QA_ROLE_LAB_USERNAME" {
		t.Fatalf("clashes %v", got)
	}
	doc, _ := rc.Marshal()
	back, err := ParseRoleCredentials(doc)
	if err != nil || len(back.Roles) != 1 || back.Roles[0] != rc.Roles[0] {
		t.Fatal("round trip")
	}
	if _, err := ParseRoleCredentials("{"); err == nil || strings.Contains(err.Error(), "{") {
		t.Fatal("parse error")
	}
}
