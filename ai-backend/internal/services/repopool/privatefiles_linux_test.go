//go:build linux

package repopool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// privateClone makes a git repo with test-data/private ignored except README.md and *.example.json.
func privateClone(t *testing.T) (*Pool, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "auto")
	priv := filepath.Join(repo, "test-data", "private")
	if err := os.MkdirAll(priv, 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(name string, args ...string) {
		cmd := exec.Command(name, args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, out)
		}
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("test-data/private/*\n!test-data/private/README.md\n!test-data/private/*.example.json\n"), 0o644)
	_ = os.WriteFile(filepath.Join(priv, "README.md"), []byte("readme"), 0o644)
	_ = os.WriteFile(filepath.Join(priv, "credentials.example.json"), []byte(`[]`), 0o644)
	must("git", "init", "-q")
	must("git", "add", "-A")
	must("git", "commit", "-q", "-m", "init")
	return New(root), repo
}

func TestPrivateFilesCRUD(t *testing.T) {
	p, repo := privateClone(t)
	ctx := context.Background()
	fi, err := p.WritePrivate(ctx, repo, "credentials.json", []byte(`[{"role":"x"}]`))
	if err != nil || fi.ReadOnly || fi.Size == 0 {
		t.Fatalf("write %+v %v", fi, err)
	}
	st, _ := os.Stat(filepath.Join(repo, "test-data", "private", "credentials.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	b, _, err := p.ReadPrivate(repo, "credentials.json")
	if err != nil || string(b) != `[{"role":"x"}]` {
		t.Fatalf("read %v", err)
	}
	files, err := p.ListPrivate(repo)
	if err != nil || len(files) != 3 {
		t.Fatalf("list %v %v", files, err)
	}
	for _, f := range files {
		if f.Name == "README.md" && !f.ReadOnly {
			t.Fatal("README must be read-only")
		}
	}
	if _, err := p.WritePrivate(ctx, repo, "credentials.example.json", []byte("[]")); !errors.Is(err, ErrPrivateReadOnly) {
		t.Fatalf("template write: %v", err)
	}
	if err := p.DeletePrivate(ctx, repo, "credentials.json"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadPrivate(repo, "credentials.json"); !errors.Is(err, ErrPrivateNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	for _, bad := range []string{"../x", ".tmp-1", "a/b", "", "x..json"} {
		if _, err := p.WritePrivate(ctx, repo, bad, nil); !errors.Is(err, ErrPrivateName) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestPrivateFilesRefuseTrackedAndNotIgnored(t *testing.T) {
	p, repo := privateClone(t)
	ctx := context.Background()
	// A tracked file (force-added) must not be written.
	_ = os.WriteFile(filepath.Join(repo, "test-data", "private", "tracked.json"), []byte("{}"), 0o644)
	cmd := exec.Command("git", "add", "-f", "test-data/private/tracked.json")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := p.WritePrivate(ctx, repo, "tracked.json", []byte("{}")); !errors.Is(err, ErrPrivateNotIgnored) {
		t.Fatalf("tracked: %v", err)
	}
	if err := p.DeletePrivate(ctx, repo, "tracked.json"); !errors.Is(err, ErrPrivateNotIgnored) {
		t.Fatalf("tracked delete: %v", err)
	}
}

func TestPrivateFilesRefuseSymlinks(t *testing.T) {
	p, repo := privateClone(t)
	ctx := context.Background()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "secret.json"), []byte(`"outside"`), 0o600)

	// A symlinked target file.
	priv := filepath.Join(repo, "test-data", "private")
	if err := os.Symlink(filepath.Join(outside, "secret.json"), filepath.Join(priv, "link.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadPrivate(repo, "link.json"); err == nil {
		t.Fatal("read through a symlinked file")
	}
	if err := p.DeletePrivate(ctx, repo, "link.json"); !errors.Is(err, ErrPrivateNotRegular) {
		t.Fatalf("delete symlink: %v", err)
	}

	// A symlinked test-data directory.
	if err := os.RemoveAll(filepath.Join(repo, "test-data")); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(outside, "private"), 0o755)
	if err := os.Symlink(outside, filepath.Join(repo, "test-data")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListPrivate(repo); !errors.Is(err, ErrPrivateDir) {
		t.Fatalf("list via symlinked dir: %v", err)
	}
	if _, _, err := p.ReadPrivate(repo, "secret.json"); err == nil {
		t.Fatal("read via symlinked dir")
	}
	if _, err := p.WritePrivate(ctx, repo, "new.json", []byte("{}")); err == nil {
		t.Fatal("write via symlinked dir")
	}
	if _, err := os.Stat(filepath.Join(outside, "private", "new.json")); err == nil {
		t.Fatal("file written outside the clone")
	}
}
