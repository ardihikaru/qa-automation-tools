package api

// CONFIGURATION_AND_SECRETS.md section 7: a product's runner env, sealed as one JSON document
// (scope product:<id>, k runner_env) and sent to playwright-executor as params.env at every
// case_run submit. It is never written to job_runs.payload.
//
//	GET  /api/products/{id}/runner-env          Admin, DevOps (secret values never returned)
//	PUT  /api/products/{id}/runner-env          real Admin {vars:[{name, secret, value?}]}
//	POST /api/products/{id}/runner-env/import   real Admin {text, mode: merge|replace}

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

type runnerVarView struct {
	Name   string  `json:"name"`
	Secret bool    `json:"secret"`
	Set    bool    `json:"set"`
	Value  *string `json:"value"`
}

type runnerEnvView struct {
	Stored         bool            `json:"stored"`
	StorageEnabled bool            `json:"storage_enabled"`
	CanEdit        bool            `json:"can_edit"`
	ReadOnlyReason string          `json:"read_only_reason"`
	EnvFile        string          `json:"env_file"`
	UpdatedBy      string          `json:"updated_by,omitempty"`
	UpdatedAt      *time.Time      `json:"updated_at,omitempty"`
	Error          string          `json:"error,omitempty"`
	Vars           []runnerVarView `json:"vars"`
	Imported       []string        `json:"imported,omitempty"`
	BadLines       []int           `json:"bad_lines,omitempty"`
}

// loadRunnerEnv opens a product's stored runner env. stored is false when there is no row.
func (r *Router) loadRunnerEnv(ctx context.Context, pid int) (env configstore.RunnerEnv, stored bool, err error) {
	st := r.config.store
	if st == nil || st.DB == nil {
		return env, false, nil
	}
	plain, err := st.Get(ctx, configstore.ProductScope(pid), configstore.RunnerEnvKey)
	if errors.Is(err, configstore.ErrNotFound) {
		return env, false, nil
	}
	if err != nil {
		return env, true, err
	}
	env, err = configstore.ParseRunnerEnv(plain)
	return env, true, err
}

func (r *Router) runnerEnvView(ctx context.Context, req *http.Request, pid int) (runnerEnvView, error) {
	v := runnerEnvView{StorageEnabled: r.configEnabled(), ReadOnlyReason: r.readOnlyReason(req), EnvFile: executorEnvFile(r.executorEnvPrefix, pid), Vars: []runnerVarView{}}
	v.CanEdit = v.ReadOnlyReason == ""
	if st := r.config.store; st != nil && st.DB != nil {
		metas, err := st.List(ctx, configstore.ProductScope(pid))
		if err != nil {
			return v, err
		}
		for _, m := range metas {
			if m.Key == configstore.RunnerEnvKey {
				v.Stored = true
				v.UpdatedBy = m.UpdatedBy
				t := m.UpdatedAt
				v.UpdatedAt = &t
			}
		}
	}
	if !v.Stored {
		return v, nil
	}
	env, _, err := r.loadRunnerEnv(ctx, pid)
	if err != nil {
		v.Error = "the stored runner env cannot be read (" + err.Error() + "); runs use the host env file"
		return v, nil
	}
	for _, x := range env.Vars {
		rv := runnerVarView{Name: x.Name, Secret: x.Secret, Set: x.Value != ""}
		if !x.Secret {
			s := x.Value
			rv.Value = &s
		}
		v.Vars = append(v.Vars, rv)
	}
	return v, nil
}

func (r *Router) handleRunnerEnv(w http.ResponseWriter, req *http.Request, pid int, sub []string) {
	ctx := req.Context()
	var exists int
	if err := r.getDB().QueryRow(ctx, `SELECT COUNT(*) FROM products WHERE id = ?`, pid).Scan(&exists); err != nil || exists == 0 {
		writeCodedError(w, http.StatusNotFound, "not_found", "product not found")
		return
	}
	isImport := len(sub) == 1 && sub[0] == "import"
	if len(sub) > 1 || (len(sub) == 1 && !isImport) {
		writeCodedError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if req.Method == http.MethodGet && !isImport {
		if !canReadConfig(req) {
			writeCodedError(w, http.StatusForbidden, "forbidden", "only Admin or DevOps can see the runner env")
			return
		}
		r.writeRunnerEnv(w, req, pid, nil, nil)
		return
	}
	if (isImport && req.Method != http.MethodPost) || (!isImport && req.Method != http.MethodPut) {
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can change the runner env")
		return
	}
	if !r.configEnabled() {
		writeCodedError(w, http.StatusConflict, "storage_disabled", "configuration storage is off: set "+configstore.EnvKey+" in the deploy env and redeploy")
		return
	}
	current, stored, err := r.loadRunnerEnv(ctx, pid)
	if err != nil && stored {
		// Replacing an unreadable document is allowed only with a full replace (import replace, or a
		// PUT that gives every secret value).
		current = configstore.RunnerEnv{}
	}
	var next configstore.RunnerEnv
	action := configstore.ActionSet
	var imported []string
	var badLines []int
	if isImport {
		var body struct {
			Text string `json:"text"`
			Mode string `json:"mode"`
		}
		if !decodeStrictJSON(w, req, 64<<10, &body) {
			return
		}
		if body.Mode != "merge" && body.Mode != "replace" {
			writeCodedError(w, http.StatusBadRequest, "invalid", "mode must be merge or replace")
			return
		}
		parsed := configstore.ParseDotenv(body.Text)
		if len(parsed.Vars) == 0 {
			writeCodedError(w, http.StatusBadRequest, "invalid", "no KEY=value line found")
			return
		}
		base := current.Vars
		if body.Mode == "replace" {
			base = nil
		}
		next.Vars = configstore.Merge(base, parsed.Vars)
		for _, v := range parsed.Vars {
			imported = append(imported, v.Name)
		}
		badLines = parsed.BadLines
		action = configstore.ActionImport
	} else {
		var body struct {
			Vars []struct {
				Name   string  `json:"name"`
				Secret bool    `json:"secret"`
				Value  *string `json:"value"`
			} `json:"vars"`
		}
		if !decodeStrictJSON(w, req, 64<<10, &body) {
			return
		}
		old := current.Map()
		wasSecret := map[string]bool{}
		for _, v := range current.Vars {
			wasSecret[v.Name] = v.Secret
		}
		for _, x := range body.Vars {
			if x.Value == nil {
				prev, ok := old[x.Name]
				if !ok {
					writeCodedError(w, http.StatusBadRequest, "invalid", x.Name+" has no stored value to keep: enter a value")
					return
				}
				// Turning a stored secret into a plain value needs a new value: the old one is never revealed.
				if wasSecret[x.Name] && !x.Secret {
					writeCodedError(w, http.StatusBadRequest, "invalid", x.Name+" was secret: enter a new value to make it a plain variable")
					return
				}
				next.Vars = append(next.Vars, configstore.RunnerVar{Name: x.Name, Value: prev, Secret: x.Secret})
				continue
			}
			next.Vars = append(next.Vars, configstore.RunnerVar{Name: x.Name, Value: *x.Value, Secret: x.Secret})
		}
	}
	if err := next.Validate(); err != nil {
		writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	// ROLE_LOGIN_CREDENTIALS.md decision 5: QA_ROLE_* belongs to the login credentials card.
	for _, v := range next.Vars {
		if strings.HasPrefix(v.Name, configstore.RoleEnvPrefix) {
			writeCodedError(w, http.StatusBadRequest, "invalid", v.Name+" is reserved for the login credentials (names starting with "+configstore.RoleEnvPrefix+")")
			return
		}
	}
	scope := configstore.ProductScope(pid)
	names := changedNames(current, next)
	if len(next.Vars) == 0 {
		if _, err := r.config.store.Delete(ctx, scope, configstore.RunnerEnvKey, configActor(req), configstore.RunnerEnvKey); err != nil {
			log.Printf("runner env: clear product %d: %v", pid, errSummary(err))
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
	} else {
		doc, err := next.Marshal()
		if err == nil {
			auditKey := configstore.JoinNames(names)
			if auditKey == "" {
				auditKey = configstore.RunnerEnvKey
			}
			err = r.config.store.Put(ctx, scope, configstore.RunnerEnvKey, doc, configActor(req), action, auditKey)
		}
		if err != nil {
			log.Printf("runner env: save product %d: %v", pid, errSummary(err))
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
	}
	r.writeRunnerEnv(w, req, pid, imported, badLines)
}

// changedNames lists the variables added, changed or removed (for the audit row; names only).
func changedNames(old, next configstore.RunnerEnv) []string {
	om, nm := old.Map(), next.Map()
	oldSecret := map[string]bool{}
	for _, v := range old.Vars {
		oldSecret[v.Name] = v.Secret
	}
	var out []string
	for _, v := range next.Vars {
		if prev, ok := om[v.Name]; !ok || prev != v.Value || oldSecret[v.Name] != v.Secret {
			out = append(out, v.Name)
		}
	}
	for _, v := range old.Vars {
		if _, ok := nm[v.Name]; !ok {
			out = append(out, "-"+v.Name)
		}
	}
	return out
}

func (r *Router) writeRunnerEnv(w http.ResponseWriter, req *http.Request, pid int, imported []string, badLines []int) {
	v, err := r.runnerEnvView(req.Context(), req, pid)
	if err != nil {
		log.Printf("runner env: view product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	v.Imported, v.BadLines = imported, badLines
	writeJSON(w, http.StatusOK, v)
}

// withRunnerEnv adds params["env"] when the product has a stored, readable runner env. It is used
// on both executor submit paths (runExecutorJob and executorRunner.RunCase). warn reports, without
// any value, that a stored env could not be used (the host env file then applies).
func (r *Router) withRunnerEnv(ctx context.Context, pid int, params map[string]interface{}, warn func(msg string)) {
	if pid <= 0 {
		return
	}
	env, stored, err := r.loadRunnerEnv(ctx, pid)
	if stored && err != nil && warn != nil {
		warn("the runner env stored in the app could not be read (" + err.Error() + "); using the host env file")
	}
	if stored && err == nil && len(env.Vars) > 0 {
		params["env"] = env.Map()
	}
	// ROLE_LOGIN_CREDENTIALS.md: role accounts go on top of a usable runner env only.
	r.addRoleCredentials(ctx, pid, env, stored && len(env.Vars) > 0, err, params, warn)
}
