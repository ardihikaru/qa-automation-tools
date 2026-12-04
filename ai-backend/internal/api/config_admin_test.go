package api

// CONFIGURATION_AND_SECRETS.md: config admin routes, restart and runner env.
// The DB-backed tests need QA_TEST_MYSQL_DSN (skipped otherwise).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/testdb"
)

// Obviously fake values, built from parts so nothing looks like a real credential.
var (
	fakeCfgKey    = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, 32))
	fakeGHToken   = "fake" + strings.Repeat("Q", 24)
	fakeExecToken = "fake" + strings.Repeat("E", 20)
	fakeEnvSecret = "fake" + strings.Repeat("P", 12)
	fakeEnvToken  = "fake" + strings.Repeat("T", 16)
	devops        = &auth.User{ID: "u-devops", Username: "ops", Role: "DevOps"}
	svcSelf       = &auth.User{ID: "u-svc", Username: "ai-service", Role: "Service"}
)

func newConfigRouter(t *testing.T) (*Router, *configstore.Store) {
	t.Helper()
	d := testdb.New(t)
	k, err := configstore.LoadKey(fakeCfgKey)
	if err != nil {
		t.Fatal(err)
	}
	st := &configstore.Store{DB: d, Key: k}
	boot := &configstore.BootState{BootID: "boot-1", BootedAt: time.Now().UTC(), Enabled: true, KeyID: k.ID(),
		Versions: map[string]string{}, Failed: map[string]string{},
		BaseEnv: map[string]string{"PLAYWRIGHT_EXECUTOR_URL": "http://10.8.0.9:8141", "PLAYWRIGHT_EXECUTOR_TOKEN": fakeExecToken,
			"AI_MANAGER_URL": "http://u:p@10.8.0.4:8099"}}
	r := NewRouter(d, nil, nil, nil)
	r.SetConfigStore(st, boot)
	must(t, d, `INSERT INTO products (id, name, repo_url, staging_url, root_dir) VALUES (1,'SUT','r1','https://staging.example.test','d1')`)
	return r, st
}

func cfgCall(r *Router, u *auth.User, method, path, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if u != nil {
		req = req.WithContext(auth.SetUser(req.Context(), u))
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestConfigRolesAndSecrecy(t *testing.T) {
	r, st := newConfigRouter(t)
	ctx := context.Background()

	// Read: Admin and DevOps; QA refused.
	if c, _ := cfgCall(r, qa, "GET", "/api/config", ""); c != 403 {
		t.Fatalf("QA read: %d", c)
	}
	if c, _ := cfgCall(r, devops, "GET", "/api/config", ""); c != 200 {
		t.Fatalf("DevOps read: %d", c)
	}
	// Write: real Admin only.
	body := `{"value":"` + fakeGHToken + `"}`
	for name, u := range map[string]*auth.User{"devops": devops, "impersonating": svcAsAdm, "service": svcSelf, "qa": qa} {
		if c, _ := cfgCall(r, u, "PUT", "/api/config/GH_TOKEN", body); c != 403 {
			t.Errorf("%s write: %d", name, c)
		}
	}
	if c, b := cfgCall(r, admin, "PUT", "/api/config/GH_TOKEN", body); c != 200 {
		t.Fatalf("admin write: %d %s", c, b)
	}
	if c, _ := cfgCall(r, admin, "PUT", "/api/config/DB_PASSWORD", `{"value":"x"}`); c != 404 {
		t.Fatalf("unknown key: %d", c)
	}
	if c, b := cfgCall(r, admin, "PUT", "/api/config/GH_TOKEN", `{"value":"short"}`); c != 400 || strings.Contains(b, "short\"") {
		t.Fatalf("invalid: %d %s", c, b)
	}
	if c, _ := cfgCall(r, admin, "PUT", "/api/config/AI_MANAGER_MODEL", `{"value":"claude-test-model"}`); c != 200 {
		t.Fatal("non-secret write")
	}

	// No response ever carries a secret value.
	for _, u := range []*auth.User{admin, devops} {
		c, b := cfgCall(r, u, "GET", "/api/config", "")
		if c != 200 {
			t.Fatalf("get: %d", c)
		}
		for _, secret := range []string{fakeGHToken, fakeExecToken, "u:p@"} {
			if strings.Contains(b, secret) {
				t.Fatalf("GET /api/config leaks a secret value or userinfo")
			}
		}
		var resp configResponse
		if err := json.Unmarshal([]byte(b), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.PendingRestart != 2 {
			t.Errorf("pending %d", resp.PendingRestart)
		}
		if (u == admin) != resp.CanEdit {
			t.Errorf("can_edit for %s", u.Role)
		}
		seen := map[string]configKeyView{}
		for _, g := range resp.Groups {
			for _, k := range g.Keys {
				seen[k.Key] = k
			}
		}
		if k := seen["GH_TOKEN"]; k.Source != "app" || !k.Set || k.Value != nil || k.LengthClass != "medium" || !k.Pending {
			t.Errorf("GH_TOKEN view %+v", k)
		}
		if k := seen["PLAYWRIGHT_EXECUTOR_TOKEN"]; k.Source != "env" || k.Value != nil {
			t.Errorf("env secret view %+v", k)
		}
		if k := seen["AI_MANAGER_MODEL"]; k.Value == nil || *k.Value != "claude-test-model" {
			t.Errorf("non-secret view %+v", k)
		}
		if k := seen["AI_MANAGER_URL"]; k.Value != nil || k.Error == "" {
			t.Errorf("an env URL with userinfo must not be echoed: %+v", k)
		}
	}
	// Impersonated Admin reads, with the reason.
	_, b := cfgCall(r, svcAsAdm, "GET", "/api/config", "")
	if !strings.Contains(b, `"read_only_reason":"impersonating"`) {
		t.Errorf("impersonating reason: %s", b)
	}

	// Audit rows hold no value.
	c, b := cfgCall(r, devops, "GET", "/api/config/audit?scope=server", "")
	if c != 200 || strings.Contains(b, fakeGHToken) || strings.Contains(b, "claude-test-model") || !strings.Contains(b, `"k":"GH_TOKEN"`) {
		t.Fatalf("audit %d %s", c, b)
	}

	// Clear goes back to the deploy env; DELETE is idempotent.
	if c, _ := cfgCall(r, admin, "DELETE", "/api/config/GH_TOKEN", ""); c != 200 {
		t.Fatal("clear")
	}
	if c, _ := cfgCall(r, admin, "DELETE", "/api/config/GH_TOKEN", ""); c != 200 {
		t.Fatal("clear twice")
	}
	if _, err := st.Get(ctx, configstore.ScopeServer, "GH_TOKEN"); err == nil {
		t.Fatal("cleared value still stored")
	}
	entries, _ := st.Audit(ctx, configstore.ScopeServer, 10)
	clears := 0
	for _, e := range entries {
		if e.Action == configstore.ActionClear {
			clears++
		}
	}
	if clears != 1 {
		t.Fatalf("clear audited %d times", clears)
	}

	// Storage disabled: writes refused with 409.
	r.config.store = &configstore.Store{DB: st.DB}
	if c, _ := cfgCall(r, admin, "PUT", "/api/config/AI_MANAGER_MODEL", `{"value":"m"}`); c != 409 {
		t.Fatalf("disabled: %d", c)
	}
}

func TestConfigCrossFieldAndTest(t *testing.T) {
	r, _ := newConfigRouter(t)
	tok := "gaos_" + strings.Repeat("a", 32)
	if c, _ := cfgCall(r, admin, "PUT", "/api/config/GAOS_API_TOKEN", `{"value":"`+tok+`"}`); c != 200 {
		t.Fatal("api token")
	}
	if c, b := cfgCall(r, admin, "PUT", "/api/config/GAOS_INBOUND_TOKEN", `{"value":"`+tok+`"}`); c != 400 || !strings.Contains(b, "must differ") {
		t.Fatalf("same inbound token: %d %s", c, b)
	}

	// The test endpoint never sends a stored token to a new URL.
	var gaosCalls atomic.Int32
	r.config.probeGAOS = func(ctx context.Context, u, tk string) (bool, string) { gaosCalls.Add(1); return true, "ok" }
	c, b := cfgCall(r, admin, "POST", "/api/config/test/gaos", `{"values":{"GAOS_API_URL":"https://elsewhere.example.test/api/v1"}}`)
	if c != 400 || !strings.Contains(b, "token_required") || gaosCalls.Load() != 0 {
		t.Fatalf("exfil guard: %d %s", c, b)
	}
	c, _ = cfgCall(r, admin, "POST", "/api/config/test/gaos", `{"values":{"GAOS_API_URL":"https://elsewhere.example.test/api/v1","GAOS_API_TOKEN":"`+"gaos_"+strings.Repeat("b", 32)+`"}}`)
	if c != 200 || gaosCalls.Load() != 1 {
		t.Fatalf("candidate pair: %d", c)
	}
	var execBearer string
	r.config.probeHTTP = func(ctx context.Context, u, bearer string) (int, error) { execBearer = bearer; return 404, nil }
	c, b = cfgCall(r, admin, "POST", "/api/config/test/executor", `{"values":{}}`)
	if c != 200 || !strings.Contains(b, `"ok":true`) || execBearer != fakeExecToken || strings.Contains(b, fakeExecToken) {
		t.Fatalf("executor test: %d %s", c, b)
	}
	if c, _ = cfgCall(r, admin, "POST", "/api/config/test/executor", `{"values":{"PLAYWRIGHT_EXECUTOR_URL":"http://203.0.113.7:1"}}`); c != 400 {
		t.Fatalf("executor exfil guard: %d", c)
	}
	if c, _ = cfgCall(r, devops, "POST", "/api/config/test/executor", `{"values":{}}`); c != 403 {
		t.Fatal("test is real Admin only")
	}
	if c, _ = cfgCall(r, admin, "POST", "/api/config/test/objectstore", `{"values":{}}`); c != 400 {
		t.Fatal("objectstore has no test")
	}
	if c, _ = cfgCall(r, admin, "POST", "/api/config/test/gaos", `{"values":{"GH_TOKEN":"`+fakeGHToken+`"}}`); c != 400 {
		t.Fatal("a key of another group is refused")
	}
}

func TestAdminRestart(t *testing.T) {
	r, _ := newConfigRouter(t)
	// No hook: 503.
	if c, _ := cfgCall(r, admin, "POST", "/api/admin/restart", `{"confirm":"restart","force":true}`); c != 503 {
		t.Fatalf("no hook: %d", c)
	}
	var hooked atomic.Int32
	r.SetRestartHook(func() { hooked.Add(1) })
	if c, _ := cfgCall(r, devops, "POST", "/api/admin/restart", `{"confirm":"restart"}`); c != 403 {
		t.Fatal("devops restart")
	}
	if c, _ := cfgCall(r, svcAsAdm, "POST", "/api/admin/restart", `{"confirm":"restart"}`); c != 403 {
		t.Fatal("impersonated restart")
	}
	if c, _ := cfgCall(r, admin, "POST", "/api/admin/restart", `{"confirm":"nope"}`); c != 400 {
		t.Fatal("confirm word")
	}
	if c, b := cfgCall(r, admin, "POST", "/api/admin/restart", `{"confirm":"restart"}`); c != 409 || !strings.Contains(b, "nothing_pending") {
		t.Fatalf("nothing pending: %d %s", c, b)
	}
	if c, _ := cfgCall(r, admin, "PUT", "/api/config/QA_SPEC_AUTO_MERGE", `{"value":"on"}`); c != 200 {
		t.Fatal("set")
	}
	c, b := cfgCall(r, admin, "GET", "/api/admin/restart/preview", "")
	if c != 200 || !strings.Contains(b, `"key":"QA_SPEC_AUTO_MERGE"`) {
		t.Fatalf("preview %d %s", c, b)
	}
	if c, b := cfgCall(r, admin, "POST", "/api/admin/restart", `{"confirm":"restart"}`); c != 202 || !strings.Contains(b, `"boot_id":"boot-1"`) {
		t.Fatalf("restart: %d %s", c, b)
	}
	if c, _ := cfgCall(r, admin, "POST", "/api/admin/restart", `{"confirm":"restart"}`); c != 409 {
		t.Fatal("second restart must be refused")
	}
	deadline := time.Now().Add(2 * time.Second)
	for hooked.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if hooked.Load() != 1 {
		t.Fatalf("hook called %d times", hooked.Load())
	}
	entries, _ := r.config.store.Audit(context.Background(), configstore.ScopeServer, 5)
	if len(entries) == 0 || entries[0].Action != configstore.ActionRestart {
		t.Fatal("restart not audited")
	}
}

func TestRunnerEnvRoutesAndSubmit(t *testing.T) {
	r, _ := newConfigRouter(t)
	ctx := context.Background()
	imp := `{"mode":"replace","text":"BASE_URL=https://staging.example.test\nADMIN_PASSWORD=` + fakeEnvSecret + `\nAPI_TOKEN=` + fakeEnvToken + `\nbroken line\n"}`
	if c, _ := cfgCall(r, devops, "POST", "/api/products/1/runner-env/import", imp); c != 403 {
		t.Fatal("devops import")
	}
	c, b := cfgCall(r, admin, "POST", "/api/products/1/runner-env/import", imp)
	if c != 200 || strings.Contains(b, fakeEnvSecret) || strings.Contains(b, fakeEnvToken) || !strings.Contains(b, `"bad_lines":[4]`) {
		t.Fatalf("import %d %s", c, b)
	}
	var v runnerEnvView
	_ = json.Unmarshal([]byte(b), &v)
	if !v.Stored || len(v.Vars) != 3 || !v.Vars[1].Secret || v.Vars[1].Value != nil || v.Vars[0].Value == nil {
		t.Fatalf("view %+v", v)
	}
	// DevOps reads names only.
	c, b = cfgCall(r, devops, "GET", "/api/products/1/runner-env", "")
	if c != 200 || strings.Contains(b, fakeEnvSecret) || !strings.Contains(b, "ADMIN_PASSWORD") {
		t.Fatalf("devops get %d", c)
	}
	// Keep a secret by sending no value; a secret cannot be flipped to plain without a new value.
	keep := `{"vars":[{"name":"BASE_URL","secret":false,"value":"https://staging.example.test"},{"name":"ADMIN_PASSWORD","secret":true},{"name":"API_TOKEN","secret":true}]}`
	if c, b := cfgCall(r, admin, "PUT", "/api/products/1/runner-env", keep); c != 200 {
		t.Fatalf("keep %d %s", c, b)
	}
	flip := `{"vars":[{"name":"ADMIN_PASSWORD","secret":false}]}`
	if c, _ := cfgCall(r, admin, "PUT", "/api/products/1/runner-env", flip); c != 400 {
		t.Fatalf("flip must be refused: %d", c)
	}
	if c, _ := cfgCall(r, admin, "PUT", "/api/products/1/runner-env", `{"vars":[{"name":"NEW","secret":true}]}`); c != 400 {
		t.Fatal("keep without stored value")
	}
	if c, _ := cfgCall(r, admin, "PUT", "/api/products/1/runner-env", `{"vars":[{"name":"PATH","secret":false,"value":"/x"}]}`); c != 400 {
		t.Fatal("reserved name")
	}
	// A merge import never turns a stored secret into a plain value.
	if c, b := cfgCall(r, admin, "POST", "/api/products/1/runner-env/import", `{"mode":"merge","text":"API_TOKEN=`+fakeEnvToken+`x"}`); c != 200 || strings.Contains(b, fakeEnvToken) {
		t.Fatalf("merge %d", c)
	}

	// The env reaches the executor's submit body, never job_runs.payload.
	var submitted atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/runs" {
			raw, _ := io.ReadAll(req.Body)
			submitted.Store(string(raw))
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"run-x","status":"queued","job_id":"job-env"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"run-x","job_id":"job-env","status":"failed","error":"stop here"}`))
	}))
	defer srv.Close()
	r.SetExecutor(executor.New(executor.Config{URL: srv.URL, Token: "t"}), time.Minute)
	payload := map[string]interface{}{"product_id": float64(1), "case_code": "TC-A-001", "repo_dir": "/r", "spec_paths": []string{"tests/web/a.spec.ts"}, "env_file": "automation-1.env"}
	job := &jobRecord{ID: "job-env", Type: "case_run", Status: jobStatusQueued, Payload: payload, CreatedAt: time.Now().UTC()}
	r.jobs.jobs[job.ID] = job
	r.upsertJobRecord(ctx, job)
	r.runExecutorJob(job.ID, "case_run", payload)
	sent, _ := submitted.Load().(string)
	if !strings.Contains(sent, `"env":{`) || !strings.Contains(sent, fakeEnvSecret) || !strings.Contains(sent, `"env_file":"automation-1.env"`) {
		t.Fatalf("submit body lacks the env")
	}
	if _, ok := payload["env"]; ok {
		t.Fatal("env leaked into the payload map")
	}
	var stored string
	if err := r.getDB().QueryRow(ctx, `SELECT CAST(payload AS CHAR) FROM job_runs WHERE id = 'job-env'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, fakeEnvSecret) || strings.Contains(stored, `"env"`) {
		t.Fatal("job_runs.payload holds the runner env")
	}

	// Unreadable row (another key): warn and fall back to the file.
	other, _ := configstore.LoadKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 32)))
	r.config.store = &configstore.Store{DB: r.getDB(), Key: other}
	params := map[string]interface{}{}
	var warned string
	r.withRunnerEnv(ctx, 1, params, func(m string) { warned = m })
	if _, ok := params["env"]; ok || warned == "" || strings.Contains(warned, fakeEnvSecret) {
		t.Fatalf("fallback: %v %q", params, warned)
	}

	// Empty set deletes the row; deleting the product removes it too.
	r.config.store.Key, _ = configstore.LoadKey(fakeCfgKey)
	if c, _ := cfgCall(r, admin, "PUT", "/api/products/1/runner-env", `{"vars":[]}`); c != 200 {
		t.Fatal("clear")
	}
	_, b = cfgCall(r, admin, "GET", "/api/products/1/runner-env", "")
	if !strings.Contains(b, `"stored":false`) {
		t.Fatalf("after clear %s", b)
	}
}

func TestChangedNames(t *testing.T) {
	old := configstore.RunnerEnv{Vars: []configstore.RunnerVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2", Secret: true}}}
	next := configstore.RunnerEnv{Vars: []configstore.RunnerVar{{Name: "A", Value: "1"}, {Name: "B", Value: "3", Secret: true}, {Name: "C", Value: "4"}}}
	if got := strings.Join(changedNames(old, next), ","); got != "B,C" {
		t.Fatalf("%s", got)
	}
	if got := strings.Join(changedNames(next, old), ","); got != "B,-C" {
		t.Fatalf("%s", got)
	}
	if lengthClass(3) != "short" || lengthClass(20) != "medium" || lengthClass(64) != "long" {
		t.Fatal("length class")
	}
}

func TestConfigRoutesWithoutDatabase(t *testing.T) {
	r := NewRouter(nil, nil, nil, nil)
	for _, p := range []string{"/api/config", "/api/admin/restart/preview"} {
		req := httptest.NewRequest("GET", p, nil).WithContext(auth.SetUser(context.Background(), admin))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}
