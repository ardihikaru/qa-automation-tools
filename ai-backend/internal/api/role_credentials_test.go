package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

var fakeRolePass = "fake" + strings.Repeat("W", 12)

func TestRoleDelivery(t *testing.T) {
	rc := configstore.RoleCredentials{Roles: []configstore.RoleCredential{{Role: "lab", Username: "AUTO-lab", Password: fakeRolePass}}}
	base := configstore.RunnerEnv{Vars: []configstore.RunnerVar{{Name: "BASE_URL", Value: "https://s.example.test"}}}
	if s, _, _ := roleDelivery(configstore.RoleCredentials{}, base, true, nil); s != roleDeliveryNone {
		t.Fatal(s)
	}
	if s, m, _ := roleDelivery(rc, base, false, nil); s != roleDeliveryNoRunnerEnv || strings.Contains(m, fakeRolePass) {
		t.Fatal(s)
	}
	if s, _, _ := roleDelivery(rc, base, true, errors.New("x")); s != roleDeliveryRunnerUnreadable {
		t.Fatal(s)
	}
	s, _, env := roleDelivery(rc, base, true, nil)
	if s != roleDeliveryOK || env.Map()["QA_ROLE_LAB_PASSWORD"] != fakeRolePass || env.Map()["BASE_URL"] == "" {
		t.Fatal(s)
	}
	big := configstore.RunnerEnv{}
	for i := 0; i < 99; i++ {
		big.Vars = append(big.Vars, configstore.RunnerVar{Name: "V" + strings.Repeat("A", i+1), Value: "1"})
	}
	if s, m, _ := roleDelivery(rc, big, true, nil); s != roleDeliveryOverLimit || strings.Contains(m, fakeRolePass) {
		t.Fatal(s)
	}
}

// Needs QA_TEST_MYSQL_DSN (skipped otherwise).
func TestRoleCredentialsRoutesAndSubmit(t *testing.T) {
	r, _ := newConfigRouter(t)
	ctx := context.Background()
	view := func(b string) roleCredentialsView {
		var v roleCredentialsView
		if err := json.Unmarshal([]byte(b), &v); err != nil {
			t.Fatalf("view: %v", err)
		}
		return v
	}
	add := `{"role":"lab","username":"AUTO-lab","password":"` + fakeRolePass + `","version":""}`

	// No automation repo: POST refused, GET still answers.
	if c, _ := cfgCall(r, admin, "POST", "/api/products/1/role-credentials", add); c != 409 {
		t.Fatalf("no automation repo: %d", c)
	}
	must(t, r.getDB(), `INSERT INTO product_repos (product_id, name, repo_url, root_dir, is_main, is_automation) VALUES (1,'auto','https://github.com/o/auto','auto-dir',1,1)`)

	// Roles.
	if c, _ := cfgCall(r, devops, "POST", "/api/products/1/role-credentials", add); c != 403 {
		t.Fatal("devops write")
	}
	if c, _ := cfgCall(r, svcAsAdm, "POST", "/api/products/1/role-credentials", add); c != 403 {
		t.Fatal("impersonated admin write")
	}
	c, b := cfgCall(r, admin, "POST", "/api/products/1/role-credentials", add)
	if c != 201 || strings.Contains(b, fakeRolePass) {
		t.Fatalf("create %d %s", c, b)
	}
	v := view(b)
	if !v.Stored || len(v.Roles) != 1 || !v.Roles[0].PasswordSet || v.Roles[0].EnvPassword != "QA_ROLE_LAB_PASSWORD" || v.Delivery != roleDeliveryNoRunnerEnv || v.AutomationRepo == nil {
		t.Fatalf("view %+v", v)
	}
	if c, _ := cfgCall(r, admin, "POST", "/api/products/1/role-credentials", strings.Replace(add, `"version":""`, `"version":"`+v.Version+`"`, 1)); c != 409 {
		t.Fatal("duplicate role")
	}
	c, b = cfgCall(r, devops, "GET", "/api/products/1/role-credentials", "")
	if c != 200 || strings.Contains(b, fakeRolePass) || !strings.Contains(b, "AUTO-lab") {
		t.Fatalf("devops get %d", c)
	}

	// PUT without a password keeps it; a stale version is refused.
	if c, _ := cfgCall(r, admin, "PUT", "/api/products/1/role-credentials/lab", `{"username":"AUTO-lab2","version":"00"}`); c != 409 {
		t.Fatal("stale put")
	}
	c, b = cfgCall(r, admin, "PUT", "/api/products/1/role-credentials/lab", `{"username":"AUTO-lab2","version":"`+v.Version+`"}`)
	if c != 200 {
		t.Fatalf("put %d %s", c, b)
	}
	v = view(b)
	rc, _, _, _ := r.loadRoleCredentials(ctx, 1)
	if rc.Roles[0].Username != "AUTO-lab2" || rc.Roles[0].Password != fakeRolePass {
		t.Fatal("password not kept")
	}

	// Runner env: QA_ROLE_* refused on write; with a stored runner env the roles reach submit.
	if c, _ := cfgCall(r, admin, "POST", "/api/products/1/runner-env/import", `{"mode":"replace","text":"QA_ROLE_X_USERNAME=a"}`); c != 400 {
		t.Fatal("reserved prefix")
	}
	if c, _ := cfgCall(r, admin, "POST", "/api/products/1/runner-env/import", `{"mode":"replace","text":"BASE_URL=https://staging.example.test"}`); c != 200 {
		t.Fatal("import")
	}
	params := map[string]interface{}{}
	warned := ""
	r.withRunnerEnv(ctx, 1, params, func(m string) { warned = m })
	env, _ := params["env"].(map[string]string)
	if warned != "" || env["QA_ROLE_LAB_PASSWORD"] != fakeRolePass || env["BASE_URL"] == "" {
		t.Fatalf("submit: %q %d", warned, len(env))
	}

	// Delete the last role removes the row.
	_, b = cfgCall(r, admin, "GET", "/api/products/1/role-credentials", "")
	v = view(b)
	if v.Delivery != roleDeliveryOK {
		t.Fatalf("delivery %s", v.Delivery)
	}
	c, b = cfgCall(r, admin, "DELETE", "/api/products/1/role-credentials/lab?version="+v.Version, "")
	if c != 200 || view(b).Stored {
		t.Fatalf("delete %d %s", c, b)
	}
	entries, _ := r.config.store.Audit(ctx, configstore.ProductScope(1), 20)
	for _, e := range entries {
		if strings.Contains(e.Key, fakeRolePass) {
			t.Fatal("value in audit")
		}
	}
}
