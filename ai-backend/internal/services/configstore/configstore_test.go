package configstore

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// Obviously fake material, built from parts so no literal looks like a credential.
var (
	fakeKeyA = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	fakeKeyB = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	fakeVal  = strings.Repeat("fake-value-", 3)
)

func mustKey(t *testing.T, raw string) *Key {
	t.Helper()
	k, err := LoadKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestLoadKey(t *testing.T) {
	if _, err := LoadKey(""); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := LoadKey("not base64 !!"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("garbage: %v", err)
	}
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))
	if _, err := LoadKey(short); !errors.Is(err, ErrBadKey) {
		t.Fatalf("16 bytes: %v", err)
	}
	if _, err := LoadKey(strings.TrimRight(fakeKeyA, "=")); err != nil {
		t.Fatalf("unpadded: %v", err)
	}
	a, b := mustKey(t, fakeKeyA), mustKey(t, fakeKeyB)
	if a.ID() == b.ID() || len(a.ID()) != 16 {
		t.Fatalf("ids %q %q", a.ID(), b.ID())
	}
	if strings.Contains(ErrBadKey.Error(), fakeKeyA) {
		t.Fatal("error must not quote the key")
	}
}

func TestSealOpen(t *testing.T) {
	k := mustKey(t, fakeKeyA)
	n, ct, err := k.Seal(ScopeServer, "GH_TOKEN", []byte(fakeVal))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte(fakeVal)) {
		t.Fatal("ciphertext holds the plaintext")
	}
	got, err := k.Open(ScopeServer, "GH_TOKEN", n, ct)
	if err != nil || string(got) != fakeVal {
		t.Fatalf("round trip: %v", err)
	}
	n2, _, _ := k.Seal(ScopeServer, "GH_TOKEN", []byte(fakeVal))
	if bytes.Equal(n, n2) {
		t.Fatal("nonce reused")
	}
	cases := map[string]func() error{
		"other key name": func() error { _, e := k.Open(ScopeServer, "GAOS_API_TOKEN", n, ct); return e },
		"other scope":    func() error { _, e := k.Open("product:1", "GH_TOKEN", n, ct); return e },
		"other key":      func() error { _, e := mustKey(t, fakeKeyB).Open(ScopeServer, "GH_TOKEN", n, ct); return e },
		"tampered ct": func() error {
			c := append([]byte(nil), ct...)
			c[0] ^= 1
			_, e := k.Open(ScopeServer, "GH_TOKEN", n, c)
			return e
		},
		"tampered nonce": func() error {
			m := append([]byte(nil), n...)
			m[0] ^= 1
			_, e := k.Open(ScopeServer, "GH_TOKEN", m, ct)
			return e
		},
		"short nonce": func() error { _, e := k.Open(ScopeServer, "GH_TOKEN", n[:4], ct); return e },
	}
	for name, f := range cases {
		if err := f(); !errors.Is(err, ErrUndecryptable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func row(t *testing.T, k *Key, key, val string) Row {
	n, ct, err := k.Seal(ScopeServer, key, []byte(val))
	if err != nil {
		t.Fatal(err)
	}
	return Row{Key: key, KeyID: k.ID(), Nonce: n, Ciphertext: ct, Version: string(rune('a' + len(key)%20))}
}

func TestApplyOverlay(t *testing.T) {
	k := mustKey(t, fakeKeyA)
	env := map[string]string{"GAOS_API_URL": "https://env.example.test", "MINIO_BUCKET": "from-env"}
	set := func(a, b string) error { env[a] = b; return nil }

	good := row(t, k, "GAOS_API_URL", "https://app.example.test")
	tampered := row(t, k, "MINIO_BUCKET", "from-app")
	tampered.Ciphertext[0] ^= 1
	otherKey := row(t, mustKey(t, fakeKeyB), "MINIO_ENDPOINT", "x:1")
	otherKey.KeyID = mustKey(t, fakeKeyB).ID()
	unknown := row(t, k, "DB_PASSWORD", fakeVal)
	hostTok := row(t, k, "QA_GIT_TOKEN__GIT_EXAMPLE_TEST", fakeVal)

	applied, versions, failed := Apply(k, []Row{good, tampered, otherKey, unknown, hostTok}, set)
	if env["GAOS_API_URL"] != "https://app.example.test" {
		t.Error("app value must beat the env")
	}
	if env["MINIO_BUCKET"] != "from-env" {
		t.Error("a failed decrypt must keep the env value")
	}
	if _, ok := env["DB_PASSWORD"]; ok {
		t.Error("a key outside the registry must never be applied")
	}
	if env["QA_GIT_TOKEN__GIT_EXAMPLE_TEST"] != fakeVal {
		t.Error("host token must be applied")
	}
	if len(applied) != 2 || len(versions) != 5 {
		t.Errorf("applied %v versions %d", applied, len(versions))
	}
	for _, k := range []string{"MINIO_BUCKET", "MINIO_ENDPOINT", "DB_PASSWORD"} {
		if failed[k] == "" {
			t.Errorf("%s should be reported failed", k)
		}
		if strings.Contains(failed[k], fakeVal) {
			t.Error("failure reason must not hold the value")
		}
	}
	// No key: nothing applied, all reported.
	env2 := map[string]string{}
	applied, _, failed = Apply(nil, []Row{good}, func(a, b string) error { env2[a] = b; return nil })
	if len(applied) != 0 || len(env2) != 0 || failed["GAOS_API_URL"] == "" {
		t.Error("disabled storage must not apply")
	}
}

func TestPending(t *testing.T) {
	bs := &BootState{Versions: map[string]string{"A": "1", "B": "2", "C": "3"}}
	got := bs.Pending([]Meta{{Key: "A", Version: "1"}, {Key: "B", Version: "9"}, {Key: "D", Version: "4"}})
	want := "B,C,D" // replaced, cleared, added
	if strings.Join(got, ",") != want {
		t.Fatalf("pending %v", got)
	}
	if len((&BootState{Versions: map[string]string{}}).Pending(nil)) != 0 {
		t.Fatal("nothing pending")
	}
}

func TestRegistry(t *testing.T) {
	es := Entries("git.example.test, bad host/x, github.com")
	var tok *Entry
	for i, e := range es {
		if e.HostToken != "" {
			tok = &es[i]
		}
	}
	if tok == nil || tok.Key != "QA_GIT_TOKEN__GIT_EXAMPLE_TEST" || !tok.Secret {
		t.Fatalf("host token entry: %+v", tok)
	}
	if _, ok := Lookup("DB_PASSWORD", ""); ok {
		t.Fatal("bootstrap keys are not editable")
	}
	if _, ok := Lookup("QA_GIT_TOKEN__GIT_EXAMPLE_TEST", ""); ok {
		t.Fatal("a token of an unlisted host is not editable")
	}
	if !Applicable("QA_GIT_TOKEN__OLD_HOST") || Applicable("QATOOL_CONFIG_KEY") {
		t.Fatal("applicable")
	}
	type tc struct {
		key, val string
		ok       bool
	}
	gaosTok := "gaos_" + strings.Repeat("x", 32)
	for _, c := range []tc{
		{"GAOS_API_URL", "https://gaos.example.test/api/v1", true},
		{"GAOS_API_URL", "http://203.0.113.5/api", false},
		{"GAOS_API_URL", "http://10.8.0.2:18301/api/v1", true},
		{"GAOS_API_URL", "https://u:p@x.example.test", false},
		{"GAOS_API_TOKEN", gaosTok, true},
		{"GAOS_API_TOKEN", "gaos_short", false},
		{"QA_SPEC_AUTO_MERGE", "maybe", false},
		{"QA_SPEC_AUTO_MERGE", "on", true},
		{"QA_GIT_HOSTS", "git.example.test,other.example.test", true},
		{"QA_GIT_HOSTS", "https://git.example.test", false},
		{"QA_GIT_HOSTS", "", true},
		{"GH_TOKEN", "", false},
		{"GH_TOKEN", "abc def ghi jkl mno pqr", false},
		{"AI_MANAGER_MODEL", "", true},
		{"AI_MANAGER_MODEL", "claude opus", false},
		{"MINIO_ENDPOINT", "s3.example.test:443", true},
		{"MINIO_ENDPOINT", "https://s3.example.test", false},
		{"MINIO_BUCKET", "Bad_Bucket", false},
		{"AI_MANAGER_URL", "ftp://x", false},
		{"GAOS_WEB_URL", "line\nbreak", false},
	} {
		e, ok := Lookup(c.key, "")
		if !ok {
			t.Fatalf("missing %s", c.key)
		}
		_, err := e.Check(c.val)
		if (err == nil) != c.ok {
			t.Errorf("%s=%q: err=%v want ok=%v", c.key, c.val, err, c.ok)
		}
		if err != nil && c.val != "" && strings.Contains(err.Error(), c.val) {
			t.Errorf("%s: message quotes the value", c.key)
		}
	}
}

func TestSnapshotEnv(t *testing.T) {
	env := map[string]string{"GH_TOKEN": fakeVal, "QA_GIT_TOKEN__H_EXAMPLE_TEST": "t"}
	got := SnapshotEnv([]string{"QA_GIT_TOKEN__H_EXAMPLE_TEST=t", "OTHER=1"}, func(k string) string { return env[k] })
	if got["GH_TOKEN"] != fakeVal || got["QA_GIT_TOKEN__H_EXAMPLE_TEST"] != "t" {
		t.Fatalf("%v", got)
	}
	if _, ok := got["OTHER"]; ok {
		t.Fatal("unrelated variables are not snapshotted")
	}
}

func TestParseDotenvAndValidate(t *testing.T) {
	text := strings.Join([]string{
		"# comment",
		"export BASE_URL=https://staging.example.test",
		"ADMIN_PASSWORD=\"" + fakeVal + "\"",
		"API_TOKEN='multi",
		"line'",
		"PLAIN=value # trailing",
		"not a line",
		"BASE_URL=https://staging2.example.test",
	}, "\n")
	r := ParseDotenv(text)
	if len(r.BadLines) != 1 || r.BadLines[0] != 7 {
		t.Fatalf("bad lines %v", r.BadLines)
	}
	m := RunnerEnv{Vars: r.Vars}.Map()
	if m["BASE_URL"] != "https://staging2.example.test" || m["ADMIN_PASSWORD"] != fakeVal || m["API_TOKEN"] != "multi\nline" || m["PLAIN"] != "value" {
		t.Fatalf("%v", m)
	}
	secret := map[string]bool{}
	for _, v := range r.Vars {
		secret[v.Name] = v.Secret
	}
	if !secret["ADMIN_PASSWORD"] || !secret["API_TOKEN"] || secret["BASE_URL"] || secret["PLAIN"] {
		t.Fatalf("secret flags %v", secret)
	}
	if len(r.Vars) != 4 {
		t.Fatalf("duplicates must collapse: %d", len(r.Vars))
	}
	bad := []RunnerEnv{
		{Vars: []RunnerVar{{Name: "1BAD"}}},
		{Vars: []RunnerVar{{Name: "PATH", Value: "/x"}}},
		{Vars: []RunnerVar{{Name: "BRAIN_TOWN_URL", Value: "x"}}},
		{Vars: []RunnerVar{{Name: "A"}, {Name: "A"}}},
		{Vars: []RunnerVar{{Name: "A", Value: strings.Repeat("v", MaxRunnerValueBytes+1)}}},
	}
	for i, e := range bad {
		if err := e.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		} else if strings.Contains(err.Error(), "vvvv") {
			t.Errorf("case %d message quotes the value", i)
		}
	}
	var many RunnerEnv
	for i := 0; i < 9; i++ {
		many.Vars = append(many.Vars, RunnerVar{Name: "V" + string(rune('A'+i)), Value: strings.Repeat("v", MaxRunnerValueBytes)})
	}
	if many.Validate() == nil {
		t.Error("total size cap")
	}
	merged := Merge([]RunnerVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}}, []RunnerVar{{Name: "B", Value: "3"}, {Name: "C", Value: "4"}})
	if len(merged) != 3 || merged[1].Value != "3" || merged[2].Name != "C" {
		t.Fatalf("merge %v", merged)
	}
	doc, _ := RunnerEnv{Vars: merged}.Marshal()
	back, err := ParseRunnerEnv(doc)
	if err != nil || len(back.Vars) != 3 {
		t.Fatalf("round trip %v", err)
	}
}
