package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

func privCall(r *Router, u *auth.User, method, name, body string) (int, string) {
	path := "/api/products/1/private-files"
	sub := []string{}
	if name != "" {
		path += "/" + name
		sub = append(sub, name)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if u != nil {
		req = req.WithContext(auth.SetUser(req.Context(), u))
	}
	w := httptest.NewRecorder()
	r.handlePrivateFiles(w, req, 1, sub)
	return w.Code, w.Body.String()
}

// Role checks happen before any DB or file access.
func TestPrivateFilesRoles(t *testing.T) {
	r := NewRouter(nil, nil, nil, nil)
	for _, u := range []*auth.User{nil, devops, svcSelf, svcAsAdm} {
		if c, _ := privCall(r, u, http.MethodGet, "", ""); c != http.StatusForbidden {
			t.Fatalf("%v: %d", u, c)
		}
	}
	if c, _ := privCall(r, admin, http.MethodGet, "..%2Fx", ""); c != http.StatusBadRequest {
		t.Fatalf("bad name: %d", c)
	}
}

// Needs QA_TEST_MYSQL_DSN (skipped otherwise).
func TestPrivateFilesRoutes(t *testing.T) {
	r, _ := newConfigRouter(t)
	root := t.TempDir()
	repo := filepath.Join(root, "auto")
	priv := filepath.Join(repo, "test-data", "private")
	_ = os.MkdirAll(priv, 0o755)
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("test-data/private/*\n!test-data/private/*.example.json\n"), 0o644)
	_ = os.WriteFile(filepath.Join(priv, "credentials.example.json"), []byte(`[]`), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-q", "-m", "i"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	r.repoPool = repopool.New(root)
	if c, _ := privCall(r, admin, http.MethodGet, "", ""); c != http.StatusConflict {
		t.Fatal("no automation repo must be 409")
	}
	must(t, r.getDB(), `INSERT INTO product_repos (product_id, name, repo_url, root_dir, is_main, is_automation) VALUES (1,'auto','https://github.com/o/auto','auto',1,1)`)

	secret := "fake" + strings.Repeat("S", 12)
	if c, b := privCall(r, admin, http.MethodPut, "credentials.json", `{"content":"{not json `+secret+`"}`); c != 400 || strings.Contains(b, secret) {
		t.Fatalf("invalid json: %d %s", c, b)
	}
	if c, b := privCall(r, admin, http.MethodPut, "credentials.json", `{"content":"[{\"password\":\"`+secret+`\"}]"}`); c != 200 {
		t.Fatalf("put %d %s", c, b)
	}
	if c, b := privCall(r, admin, http.MethodGet, "credentials.json", ""); c != 200 || !strings.Contains(b, secret) {
		t.Fatalf("get %d", c)
	}
	if c, _ := privCall(r, admin, http.MethodPut, "credentials.example.json", `{"content":"[]"}`); c != http.StatusConflict {
		t.Fatal("template write must be refused")
	}
	if c, b := privCall(r, admin, http.MethodGet, "", ""); c != 200 || !strings.Contains(b, `"credentials.json"`) || strings.Contains(b, secret) {
		t.Fatalf("list %d", c)
	}
	entries, _ := r.config.store.Audit(context.Background(), "repo:1", 10)
	if len(entries) < 2 {
		t.Fatalf("audit rows %d", len(entries))
	}
	if c, _ := privCall(r, admin, http.MethodDelete, "credentials.json", ""); c != http.StatusNoContent {
		t.Fatal("delete")
	}
}
